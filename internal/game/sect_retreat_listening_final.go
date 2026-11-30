package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"gorm.io/gorm"
)

var sectRetreatListeningFinalMu sync.Mutex

// RunSectRetreatFinalListening finalizes only retreats with a saved baseline.
func RunSectRetreatFinalListening(now time.Time) error {
	if storage.DB == nil || !sectRetreatListeningFinalMu.TryLock() {
		return nil
	}
	defer sectRetreatListeningFinalMu.Unlock()
	var due []model.SectCaveRetreat
	if err := storage.DB.Where("listening_final_next_at IS NOT NULL AND julianday(listening_final_next_at) <= julianday(?) AND julianday(end_at) <= julianday(?)", now, now).
		Order("listening_final_next_at, id").Limit(50).Find(&due).Error; err != nil {
		return err
	}
	return errors.Join(runListeningSyncBatch(len(due), func(i int) error {
		if err := finalizeSectRetreatListening(due[i], now); err != nil {
			return fmt.Errorf("retreat=%d: %w", due[i].ID, err)
		}
		return nil
	})...)
}

func finalizeSectRetreatListening(retreat model.SectCaveRetreat, now time.Time) error {
	if now.Before(retreat.EndAt) {
		return nil
	}
	snapshot, err := decodeSectRetreatListeningSnapshot(retreat)
	if err != nil {
		result := storage.DB.Model(&retreat).Where("listening_snapshot_json = ?", retreat.ListeningSnapshotJSON).
			UpdateColumn("listening_final_next_at", nil)
		return errors.Join(err, result.Error)
	}
	var bound int64
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ? AND abs_user_id = ?", retreat.UserID, snapshot.AbsUserID).Count(&bound).Error; err != nil {
		return err
	}
	next := snapshot
	if bound != 0 && !snapshot.Finalized {
		// Match the ordinary bonus basis without writing the final activity
		// sample into the user's daily ledger or bypassing its own cadence.
		project := func(days map[string]float64, requestedAt, capAt, start time.Time, savedSeconds float64, activity *model.ActivityListeningSnapshot) (float64, error) {
			for day, raw := range days {
				seconds, err := sectRetreatFinalBonusBasis(retreat.UserID, snapshot.AbsUserID, day, raw, requestedAt, capAt)
				if err != nil {
					return 0, err
				}
				days[day] = seconds
			}
			return projectSectRetreatListeningDays(days, requestedAt, capAt, start, savedSeconds, activity)
		}
		_, changed, err := sampleActivityListeningSnapshot("sect-retreat:final", retreat.ID, snapshot.AbsUserID, snapshot.StartedAt,
			retreat.EndAt, now, snapshot.Seconds, &next.ActivityListeningSnapshot, true, activityFinalSnapshotGrace, project)
		if err != nil && !errors.Is(err, ErrActivitySnapshotPending) {
			return err
		}
		if !changed {
			return nil
		}
	}
	listeningRefreshMu.RLock()
	defer listeningRefreshMu.RUnlock()
	return storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		bindingErr := lockCurrentListeningBindingInTx(tx, retreat.UserID, snapshot.AbsUserID)
		if bindingErr != nil && !errors.Is(bindingErr, ErrListeningBindingChanged) {
			return bindingErr
		}
		if bound == 0 || bindingErr != nil {
			next = snapshot
			next.Finalized = true
			next.FinalFallbackReason = "binding_changed"
			next.FinalNextRetryAt = nil
		}
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		result := tx.Model(&retreat).Where("listening_snapshot_json = ? AND listening_final_next_at IS NOT NULL", retreat.ListeningSnapshotJSON).
			UpdateColumns(map[string]any{
				"listening_snapshot_json": string(encoded), "listening_final_next_at": next.FinalNextRetryAt,
			})
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		if !next.Finalized || bindingErr != nil || next.DailyInputJSON == snapshot.DailyInputJSON {
			return nil
		}
		day := SectDayKey(retreat.EndAt.Add(-time.Nanosecond))
		retreat.ListeningSnapshotJSON = string(encoded)
		seconds, err := sectRetreatSnapshotSecondsForDay(retreat, sectStartOfDay(retreat.EndAt.Add(-time.Nanosecond)))
		if err != nil {
			return err
		}
		if seconds > 0 {
			row := model.DailyListeningStat{
				UserID: retreat.UserID, AbsUserID: snapshot.AbsUserID, DayKey: day, Source: model.ListeningSourceRetreatBonus,
			}
			if err := tx.Where("user_id = ? AND day_key = ?", row.UserID, row.DayKey).FirstOrCreate(&row).Error; err != nil {
				return err
			}
		}
		_, err = settleCultivationListeningInTx(tx, retreat.UserID, time.Now())
		return err
	})
}

func sectRetreatFinalBonusBasis(userID int64, absID, day string, raw float64, requestedAt, capAt time.Time) (float64, error) {
	record := newOfficialDailyListeningRecord(userID, absID, day, raw, requestedAt, capAt)
	var old model.DailyListeningStat
	err := storage.DB.Where("user_id = ? AND day_key = ?", userID, day).First(&old).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return record.CappedSeconds, nil
	case err != nil:
		return 0, err
	case old.Source == model.ListeningSourceRetreatBonus:
		return record.CappedSeconds, nil
	case old.AbsUserID != absID:
		return 0, ErrListeningBindingChanged
	case !old.OfficialPolicy:
		mergeOfficialDailyRecord(&record, old, true, capAt)
	default:
		// The activity snapshot supplies its own high-water mark. Import
		// only the daily conversion baseline, never a later normal sample.
		record.OfficialPolicy = true
		record.OfficialBaselineSeconds = old.OfficialBaselineSeconds
		record.OfficialBaselineCreditedSeconds = old.OfficialBaselineCreditedSeconds
	}
	return record.BonusListeningSeconds(), nil
}
