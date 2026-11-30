package game

import (
	"encoding/json"
	"log"
	"sort"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/textfmt"
)

func logDailyListeningDiagnostic(event string, userID int64, absUserID string, fields map[string]any) {
	fields["event"], fields["user_id"], fields["abs_user_id"] = event, userID, absUserID
	body, err := json.Marshal(fields)
	if err != nil {
		log.Printf("ABS listening trace encode failed: user=%d event=%s err=%s", userID, event, textfmt.FormatPlainError(err))
		return
	}
	log.Printf("ABS listening trace: %s", body)
}

func logDailyListeningRefresh(userID int64, absUserID string, force bool, startedAt, fetchedAt time.Time, statsDuration time.Duration, status int, outcome, failure string) {
	logDailyListeningDiagnostic("refresh", userID, absUserID, map[string]any{
		"started_at": startedAt, "duration_ms": time.Since(startedAt).Milliseconds(),
		"fetched_at": fetchedAt, "stats_duration_ms": statsDuration.Milliseconds(),
		"force": force, "http_status": status, "outcome": outcome, "error": failure,
	})
}

func logDailyListeningWrite(userID int64, absUserID string, previous, records []model.DailyListeningStat, fetchedAt time.Time) {
	before := make(map[string]model.DailyListeningStat, len(previous))
	for _, stat := range previous {
		before[stat.DayKey] = stat
	}
	type dayChange struct {
		DayKey                 string          `json:"day_key"`
		PreviousPresent        bool            `json:"previous_present"`
		PreviousRawSeconds     float64         `json:"previous_raw_seconds"`
		RawSeconds             float64         `json:"raw_seconds"`
		PreviousEffectiveHours float64         `json:"previous_effective_hours"`
		EffectiveHours         float64         `json:"effective_hours"`
		PreviousFetchedAt      time.Time       `json:"previous_fetched_at"`
		Source                 string          `json:"source"`
		Outcome                string          `json:"outcome"`
		OfficialSeconds        float64         `json:"official_seconds"`
		CreditedSeconds        float64         `json:"credited_seconds"`
		Validation             json.RawMessage `json:"validation,omitempty"`
	}
	changes := make([]dayChange, 0)
	yesterday := SectDayKey(fetchedAt.AddDate(0, 0, -1))
	for _, stat := range records {
		old, exists := before[stat.DayKey]
		// Keep every recent observation and every change to an existing historic
		// day, without logging an entire imported history on first registration.
		if stat.DayKey < yesterday && (!exists || (old.RawSeconds == stat.RawSeconds && old.CappedSeconds == stat.CappedSeconds && old.EffectiveHours == stat.EffectiveHours && old.Source == stat.Source && old.ValidationJSON == stat.ValidationJSON)) {
			continue
		}
		changes = append(changes, dayChange{
			DayKey: stat.DayKey, PreviousPresent: exists, PreviousRawSeconds: old.RawSeconds, RawSeconds: stat.RawSeconds,
			PreviousEffectiveHours: old.EffectiveHours, EffectiveHours: stat.EffectiveHours, PreviousFetchedAt: old.LastFetchedAt,
			Source: stat.Source, Outcome: "applied", OfficialSeconds: stat.OfficialRawSeconds, CreditedSeconds: stat.CappedSeconds,
			Validation: json.RawMessage(stat.ValidationJSON),
		})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].DayKey < changes[j].DayKey })
	logDailyListeningDiagnostic("write", userID, absUserID, map[string]any{"fetched_at": fetchedAt, "days": changes})
}
