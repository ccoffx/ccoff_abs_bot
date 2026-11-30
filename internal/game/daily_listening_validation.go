package game

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

type dailyListeningValidationDetail struct {
	Version               int            `json:"version"`
	OfficialSeconds       float64        `json:"official_seconds"`
	AdjustedSeconds       float64        `json:"adjusted_seconds"`
	CreditedSeconds       float64        `json:"credited_seconds"`
	OverlapSeconds        float64        `json:"overlap_seconds"`
	ElapsedLimitSeconds   float64        `json:"elapsed_limit_seconds"`
	EstimatedAllocation   bool           `json:"estimated_allocation"`
	ObservedSourceSeconds *float64       `json:"observed_source_seconds,omitempty"`
	Anomalies             map[string]int `json:"anomalies,omitempty"`
}

func validDailyListeningDayKey(dayKey string) bool {
	dayKey = strings.TrimSpace(dayKey)
	if len(dayKey) != len(time.DateOnly) {
		return false
	}
	parsed, err := time.ParseInLocation(time.DateOnly, dayKey, storage.DailyOperationsLocation)
	return err == nil && parsed.Format(time.DateOnly) == dayKey
}

func dailyListeningCreditSeconds(day string, raw float64, now time.Time) float64 {
	return math.Min(cappedListeningSeconds(raw), dailyListeningElapsedLimit(day, now))
}

func dailyListeningElapsedLimit(day string, now time.Time) float64 {
	start, err := time.ParseInLocation("2006-01-02", day, storage.DailyOperationsLocation)
	if err != nil || !now.After(start) {
		return 0
	}
	return math.Min(now.Sub(start).Seconds(), start.AddDate(0, 0, 1).Sub(start).Seconds())
}

func dailyListeningValidationNotice(stat model.DailyListeningStat) string {
	var detail dailyListeningValidationDetail
	if json.Unmarshal([]byte(stat.ValidationJSON), &detail) != nil {
		return ""
	}
	parts := []string{}
	if detail.Anomalies["official_decrease_retained"] > 0 {
		parts = append(parts, "ABS 时长减少，保留已认可时长，待管理员核查")
	}
	if detail.OverlapSeconds > 1e-6 {
		parts = append(parts, fmt.Sprintf("已去除重叠听书 %.2f 小时", detail.OverlapSeconds/3600))
	}
	if detail.Anomalies["daily_elapsed_limit"] > 0 || detail.Anomalies["future_session_time"] > 0 || detail.Anomalies["listening_exceeds_wall"] > 0 {
		parts = append(parts, "超出实际时间范围的部分未计入")
	}
	if detail.Anomalies["invalid_session_time"] > 0 || detail.Anomalies["allocation_uncertain"] > 0 {
		parts = append(parts, "无法确认归属的部分暂未计入")
	}
	if detail.EstimatedAllocation {
		parts = append(parts, "含暂停会话的时间分配为估算")
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n听书校验：" + strings.Join(parts, "；") + "。"
}
