package game

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"gorm.io/gorm"
)

var listeningDayCloseMu sync.Mutex

const listeningDayCloseSeedKey = "listening_day_close_seed_day"

// Seed missing dates once and retain failed requests across later midnights.
func seedListeningDayCloses(now time.Time) error {
	today := sectStartOfDay(now)
	return storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE users SET id = id WHERE id = (SELECT MIN(id) FROM users)").Error; err != nil {
			return err
		}
		var state model.SystemConfig
		err := tx.Where("key = ?", listeningDayCloseSeedKey).First(&state).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		first := today.AddDate(0, 0, -1)
		if state.Value != "" {
			last, err := time.ParseInLocation(time.DateOnly, state.Value, storage.DailyOperationsLocation)
			if err != nil {
				return err
			}
			first = last.AddDate(0, 0, 1)
		}
		for day := first; day.Before(today); day = day.AddDate(0, 0, 1) {
			dayKey := SectDayKey(day)
			if err := tx.Exec(`
INSERT INTO listening_day_closes (user_id, abs_user_id, day_key, status)
SELECT u.telegram_id, u.abs_user_id, ?, CASE WHEN s.id IS NULL THEN 'pending' ELSE 'completed' END
  FROM users AS u
  LEFT JOIN daily_listening_stats AS s ON s.user_id = u.telegram_id AND s.abs_user_id = u.abs_user_id
   AND s.day_key = ? AND s.deleted_at IS NULL AND s.archived = 1
 WHERE u.deleted_at IS NULL AND TRIM(u.abs_user_id) <> '' AND u.status <> 'unbound'
   AND (u.created_at IS NULL OR julianday(u.created_at) < julianday(?))
 ON CONFLICT(user_id, abs_user_id, day_key) DO NOTHING`, dayKey, dayKey, day.AddDate(0, 0, 1)).Error; err != nil {
				return err
			}
		}
		if err := tx.Exec(`
INSERT INTO listening_day_closes (user_id, abs_user_id, day_key, status)
SELECT s.user_id, s.abs_user_id, s.day_key, 'pending'
  FROM daily_listening_stats AS s
  JOIN users AS u ON u.telegram_id = s.user_id AND u.abs_user_id = s.abs_user_id
 WHERE s.deleted_at IS NULL AND u.deleted_at IS NULL AND TRIM(u.abs_user_id) <> '' AND u.status <> 'unbound'
   AND s.day_key < ? AND s.archived = 0 AND (s.official_policy = 1 OR s.source = ?)
 ON CONFLICT(user_id, abs_user_id, day_key) DO NOTHING`, SectDayKey(today), model.ListeningSourceRetreatBonus).Error; err != nil {
			return err
		}
		if first.Before(today) {
			return storage.UpsertSystemConfigValueInTx(tx, listeningDayCloseSeedKey, SectDayKey(today.AddDate(0, 0, -1)))
		}
		return nil
	})
}

func ClosePreviousListeningDay(now time.Time) error {
	if storage.DB == nil || abs.DefaultClient == nil {
		return errors.New("LISTENING_DAY_CLOSE_NOT_READY")
	}
	if !listeningDayCloseMu.TryLock() {
		return nil
	}
	defer listeningDayCloseMu.Unlock()
	if err := seedListeningDayCloses(now); err != nil {
		return err
	}
	var pending []model.ListeningDayClose
	if err := storage.DB.Where("status = ?", "pending").Order("day_key, id").Find(&pending).Error; err != nil {
		return err
	}
	failures := runListeningSyncBatch(len(pending), func(i int) error {
		entry := pending[i]
		if err := closeListeningDay(entry, entry.DayKey); err != nil {
			return fmt.Errorf("user=%d day=%s: %w", entry.UserID, entry.DayKey, err)
		}
		return nil
	})
	return errors.Join(failures...)
}

func closeListeningDay(entry model.ListeningDayClose, day string) error {
	listeningRefreshMu.RLock()
	defer listeningRefreshMu.RUnlock()
	var bound int64
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ? AND abs_user_id = ? AND status <> ?", entry.UserID, entry.AbsUserID, "unbound").Count(&bound).Error; err != nil {
		return err
	}
	if bound == 0 {
		return storage.DB.Model(&entry).Where("user_id = ? AND abs_user_id = ? AND status = ?", entry.UserID, entry.AbsUserID, "pending").Update("status", "cancelled").Error
	}
	if day >= SectDayKey(time.Now()) {
		return errors.New("LISTENING_DAY_CLOSE_NOT_PAST")
	}
	sample, err := sampleListeningDay(listeningDaySampleRequest{
		AbsUserID: entry.AbsUserID, Day: day, Priority: listeningRequestNormal, QueueWait: listeningQueryWait,
	})
	if err != nil {
		return err
	}
	fetchedAt, now := sample.RequestedAt, sample.CompletedAt
	record := newOfficialDailyListeningRecord(entry.UserID, entry.AbsUserID, day, sample.Seconds, fetchedAt, now)
	record.Archived = true
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		if err := lockCurrentListeningBindingInTx(tx, entry.UserID, entry.AbsUserID); err != nil {
			return err
		}
		var old model.DailyListeningStat
		var request model.ListeningDayClose
		if err := tx.First(&request, entry.ID).Error; err != nil {
			return err
		}
		if request.Status != "pending" {
			return nil
		}
		err := tx.Where("user_id = ? AND day_key = ?", entry.UserID, day).First(&old).Error
		exists := err == nil
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		observed := exists && old.Source != model.ListeningSourceRetreatBonus
		if observed && (old.Archived || strings.TrimSpace(old.AbsUserID) != entry.AbsUserID) {
			return tx.Model(&request).Update("status", "completed").Error
		}
		if old.LastFetchedAt.After(fetchedAt) && !old.LastFetchedAt.After(now) {
			return errors.New("LISTENING_DAY_CLOSE_STALE")
		}
		mergeOfficialDailyRecord(&record, old, observed, now)
		if !observed {
			var profile model.Cultivation
			err := tx.Where("user_id = ?", entry.UserID).First(&profile).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if profile.OfficialDailyBaselineBefore != "" && day < profile.OfficialDailyBaselineBefore {
				record.OfficialBaselineKind = "historical_excluded"
				record.OfficialBaselineSeconds = record.CappedSeconds
				record.EffectiveHours = 0
			}
		}
		record.RefreshReason = "abs_day_close"
		if exists {
			record.ID = old.ID
			err = updateOfficialDailyRecordInTx(tx, &record)
		} else {
			err = tx.Create(&record).Error
		}
		if err != nil {
			return err
		}
		// The input cache is invalidated by the daily-row update. The report's
		// current-day fetch time belongs to the independent ordinary refresh.
		if _, err = settleCultivationListeningInTx(tx, entry.UserID, now); err != nil {
			return err
		}
		return tx.Model(&request).Update("status", "completed").Error
	})
	if errors.Is(err, ErrListeningBindingChanged) {
		return storage.DB.Model(&entry).Where("user_id = ? AND abs_user_id = ? AND status = ?", entry.UserID, entry.AbsUserID, "pending").Update("status", "cancelled").Error
	}
	return err
}
