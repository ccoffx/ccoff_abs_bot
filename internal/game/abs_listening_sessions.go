package game

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

type absListeningSession struct {
	SessionKey       string
	ListeningSeconds float64
	HasListeningTime bool
	StartedAt        time.Time
	UpdatedAt        time.Time
}

func parseABSSessionsPayload(body []byte) ([]map[string]interface{}, error) {
	var response struct {
		Sessions []map[string]interface{} `json:"sessions"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	if response.Sessions == nil {
		return nil, fmt.Errorf("ABS_SESSIONS_FIELD_MISSING")
	}
	return response.Sessions, nil
}

func parseABSListeningSession(raw map[string]interface{}) (absListeningSession, bool) {
	sessionKey, _ := raw["id"].(string)
	if strings.TrimSpace(sessionKey) == "" {
		return absListeningSession{}, false
	}
	startedAt, hasStart := timeValue(raw["startedAt"])
	updatedAt, hasUpdate := timeValue(raw["updatedAt"])
	listeningSeconds, hasListeningTime := raw["timeListening"].(float64)

	if !hasListeningTime && !hasStart && !hasUpdate {
		return absListeningSession{}, false
	}

	return absListeningSession{
		SessionKey:       textfmt.FormatPlainValue(sessionKey),
		ListeningSeconds: listeningSeconds,
		HasListeningTime: hasListeningTime,
		StartedAt:        startedAt,
		UpdatedAt:        updatedAt,
	}, true
}

func absSessionBelongsToUser(raw map[string]interface{}, absUserID string) bool {
	want := strings.TrimSpace(absUserID)
	if want == "" {
		return false
	}
	got, _ := raw["userId"].(string)
	return strings.TrimSpace(got) == want
}

func splitDurationByBeijingDay(start time.Time, end time.Time) map[string]float64 {
	result := make(map[string]float64)
	if !end.After(start) {
		return result
	}
	loc := storage.DailyOperationsLocation
	cursor := start
	for cursor.Before(end) {
		local := cursor.In(loc)
		nextLocalMidnight := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
		next := nextLocalMidnight
		if next.After(end) {
			next = end
		}
		if next.After(cursor) {
			result[local.Format("2006-01-02")] += next.Sub(cursor).Seconds()
		}
		cursor = next
	}
	return result
}

func timeValue(raw interface{}) (time.Time, bool) {
	switch v := raw.(type) {
	case time.Time:
		return v, !v.IsZero()
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return time.Time{}, false
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z07:00", "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t, true
			}
			if t, err := time.ParseInLocation(layout, s, storage.DailyOperationsLocation); err == nil {
				return t, true
			}
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return unixFlexibleTime(n)
		}
	case float64:
		return unixFlexibleTime(int64(v))
	case int64:
		return unixFlexibleTime(v)
	case int:
		return unixFlexibleTime(int64(v))
	case json.Number:
		n, err := v.Int64()
		if err == nil {
			return unixFlexibleTime(n)
		}
	}
	return time.Time{}, false
}

func unixFlexibleTime(n int64) (time.Time, bool) {
	if n <= 0 {
		return time.Time{}, false
	}
	if n > 1_000_000_000_000 {
		return time.UnixMilli(n), true
	}
	return time.Unix(n, 0), true
}
