package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/textfmt"
)

// Legacy evidence stores the proven seconds by session key and Beijing day.
type sectRetreatListeningEvidence map[string]map[string]float64

func decodeSectRetreatEvidence(retreat model.SectCaveRetreat) (sectRetreatListeningEvidence, error) {
	evidence := make(sectRetreatListeningEvidence)
	if retreat.ListeningEvidenceJSON != "" {
		if err := json.Unmarshal([]byte(retreat.ListeningEvidenceJSON), &evidence); err != nil {
			return nil, fmt.Errorf("retreat %d listening evidence: %w", retreat.ID, err)
		}
	}
	if evidence == nil {
		evidence = make(sectRetreatListeningEvidence)
	}
	for _, days := range evidence {
		for day, seconds := range days {
			if !validDailyListeningDayKey(day) || seconds < 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
				return nil, fmt.Errorf("retreat %d invalid listening evidence", retreat.ID)
			}
		}
	}
	return evidence, nil
}

func provenSectRetreatSecondsForDay(retreat model.SectCaveRetreat, day time.Time) (float64, error) {
	if retreat.ListeningEvidenceJSON == "" {
		return 0, nil
	}
	evidence, err := decodeSectRetreatEvidence(retreat)
	if err != nil {
		return 0, err
	}
	start, end := retreat.StartAt, retreat.EndAt
	if start.Before(day) {
		start = day
	}
	if next := day.AddDate(0, 0, 1); end.After(next) {
		end = next
	}
	if !end.After(start) {
		return 0, nil
	}
	total := 0.0
	for _, days := range evidence {
		total += days[SectDayKey(day)]
	}
	return math.Min(total, end.Sub(start).Seconds()), nil
}

// The activity projection already handles Beijing day rollover and retained
// daily high-water marks. Retreats keep the individual days for bonus rates.
type sectRetreatListeningSnapshot struct {
	AbsUserID string
	StartedAt time.Time
	model.ActivityListeningSnapshot
}

func startSectRetreatListeningInTx(tx *gorm.DB, userID int64, absID string, requestedAt, at time.Time) (float64, string, error) {
	absID = strings.TrimSpace(absID)
	if absID == "" {
		return 0, "", ErrListeningNotFresh
	}
	var stat model.DailyListeningStat
	day := SectDayKey(at)
	if err := tx.Where("user_id = ? AND abs_user_id = ? AND day_key = ? AND archived = ?", userID, absID, day, false).First(&stat).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, "", ErrListeningNotFresh
		}
		return 0, "", err
	}
	if requestedAt.IsZero() || stat.LastFetchedAt.Before(requestedAt) || SectDayKey(requestedAt) != day || !listeningDailyTimestampFresh(stat.LastFetchedAt, at, ListeningMaxAge) {
		return 0, "", ErrListeningNotFresh
	}
	base := stat.BonusListeningSeconds()
	snapshot := sectRetreatListeningSnapshot{
		AbsUserID:                 absID,
		StartedAt:                 at,
		ActivityListeningSnapshot: newActivityListeningSnapshot(map[string]float64{day: base}, at),
	}
	encoded, err := json.Marshal(snapshot)
	return base, string(encoded), err
}

func decodeSectRetreatListeningSnapshot(retreat model.SectCaveRetreat) (sectRetreatListeningSnapshot, error) {
	var snapshot sectRetreatListeningSnapshot
	if err := json.Unmarshal([]byte(retreat.ListeningSnapshotJSON), &snapshot); err != nil {
		return snapshot, fmt.Errorf("retreat %d listening snapshot: %w", retreat.ID, err)
	}
	lastSampleAt := retreat.EndAt
	if snapshot.Finalized {
		lastSampleAt = lastSampleAt.Add(activityFinalSnapshotGrace)
	}
	if snapshot.AbsUserID == "" || snapshot.StartedAt.Before(retreat.StartAt) || !snapshot.StartedAt.Before(retreat.EndAt) ||
		snapshot.FetchedAt == nil || snapshot.FetchedAt.Before(snapshot.StartedAt) || snapshot.FetchedAt.After(lastSampleAt) || (!snapshot.Finalized && snapshot.FetchedAt.Equal(lastSampleAt)) ||
		snapshot.BaselineDay != SectDayKey(snapshot.StartedAt) || snapshot.BaselineSeconds < 0 || math.IsNaN(snapshot.BaselineSeconds) || math.IsInf(snapshot.BaselineSeconds, 0) {
		return snapshot, fmt.Errorf("retreat %d invalid listening snapshot", retreat.ID)
	}
	return snapshot, nil
}

// Run inside the ordinary listening transaction, before the shared settlement.
// An archived day or a response completed at/after the deadline cannot
// replace a previously accepted observation.
func advanceSectRetreatListeningInTx(tx *gorm.DB, stat model.DailyListeningStat, at time.Time) error {
	if stat.Archived || stat.DayKey != SectDayKey(at) || stat.LastFetchedAt.After(at) {
		return nil
	}
	var retreats []model.SectCaveRetreat
	if err := tx.Where("user_id = ? AND status = ?", stat.UserID, sectRetreatStatusActive).
		Where("julianday(start_at) <= julianday(?) AND julianday(end_at) >= julianday(?)", stat.LastFetchedAt, at).
		Find(&retreats).Error; err != nil {
		return err
	}
	for _, retreat := range retreats {
		if stat.LastFetchedAt.Before(retreat.StartAt) || !at.Before(retreat.EndAt) {
			continue
		}
		days := map[string]float64{stat.DayKey: stat.BonusListeningSeconds()}
		var snapshot sectRetreatListeningSnapshot
		if retreat.ListeningSnapshotJSON == "" {
			// Existing retreats resume from their first ordinary sample. The
			// former session evidence remains available for earlier playback.
			if retreat.ListeningScanAbsUserID != "" && retreat.ListeningScanAbsUserID != stat.AbsUserID {
				continue
			}
			snapshot = sectRetreatListeningSnapshot{
				AbsUserID:                 stat.AbsUserID,
				StartedAt:                 at,
				ActivityListeningSnapshot: newActivityListeningSnapshot(days, at),
			}
		} else {
			var err error
			snapshot, err = decodeSectRetreatListeningSnapshot(retreat)
			if err != nil {
				log.Printf("闭关听书快照读取失败: %s", textfmt.FormatPlainError(err))
				continue
			}
			if snapshot.Finalized || snapshot.AbsUserID != stat.AbsUserID || !at.After(*snapshot.FetchedAt) {
				continue
			}
			seconds, err := projectSectRetreatListeningDays(days, stat.LastFetchedAt, at, snapshot.StartedAt, snapshot.Seconds, &snapshot.ActivityListeningSnapshot)
			if err != nil {
				log.Printf("闭关听书快照计算失败: %s", textfmt.FormatPlainError(err))
				continue
			}
			snapshot.Seconds, snapshot.FetchedAt = seconds, &at
		}
		encoded, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		nextAt := retreat.ListeningFinalNextAt
		if nextAt == nil {
			nextAt = &retreat.EndAt
		}
		if err := tx.Model(&retreat).UpdateColumns(map[string]any{
			"listening_snapshot_json": string(encoded), "listening_final_next_at": nextAt,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

func projectSectRetreatListeningDays(days map[string]float64, requestedAt, capAt, start time.Time, savedSeconds float64, snapshot *model.ActivityListeningSnapshot) (float64, error) {
	// Cap each day's increment separately so a subsequent day's observation
	// cannot increase the earlier day's progress.
	day := SectDayKey(requestedAt)
	if raw, ok := days[day]; ok && day == SectDayKey(capAt) {
		dayStart := sectStartOfDay(capAt)
		if dayStart.Before(start) {
			dayStart = start
		}
		limit := capAt.Sub(dayStart).Seconds()
		if day == snapshot.BaselineDay {
			limit += snapshot.BaselineSeconds
		}
		days[day] = min(raw, limit)
	}
	return advanceActivityListeningDays(days, requestedAt, capAt, start, savedSeconds, snapshot)
}

func sectRetreatSnapshotSecondsForDay(retreat model.SectCaveRetreat, day time.Time) (float64, error) {
	if retreat.ListeningSnapshotJSON == "" {
		return 0, nil
	}
	snapshot, err := decodeSectRetreatListeningSnapshot(retreat)
	if err != nil {
		return 0, err
	}
	inputs, err := decodeActivityDailyListeningInputs(&snapshot.ActivityListeningSnapshot, SectDayKey(*snapshot.FetchedAt))
	if err != nil {
		return 0, err
	}
	dayKey := SectDayKey(day)
	seconds := inputs[dayKey].Seconds
	if dayKey == snapshot.BaselineDay {
		seconds -= snapshot.BaselineSeconds
	}
	start := day
	if start.Before(snapshot.StartedAt) {
		start = snapshot.StartedAt
	}
	end := minTime(day.AddDate(0, 0, 1), minTime(retreat.EndAt, *snapshot.FetchedAt))
	return min(max(0, seconds), max(0, end.Sub(start).Seconds())), nil
}

func validateSectRetreatListening(retreat model.SectCaveRetreat) error {
	if _, err := decodeSectRetreatEvidence(retreat); err != nil {
		return err
	}
	if retreat.ListeningSnapshotJSON == "" {
		return nil
	}
	_, err := sectRetreatSnapshotSecondsForDay(retreat, sectStartOfDay(retreat.StartAt))
	return err
}
