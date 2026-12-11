package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
	"gorm.io/gorm"
)

// Scheduling and bounded requests may finish slightly after the cutoff.
// A restart or a later retry must never include arbitrary post-event listening.
const (
	activityFinalSnapshotGrace    = 2 * time.Minute
	activityLiveListeningInterval = 2 * time.Minute
	activitySchedulerInterval     = 15 * time.Second
	activityClosingSampleLead     = 2 * activitySchedulerInterval
	activityFinalRetryInterval    = 15 * time.Second
)

var ErrActivitySnapshotPending = errors.New("ACTIVITY_FINAL_SNAPSHOT_PENDING")

type activityDailyListeningInput struct {
	Seconds  float64 `json:"s"`
	Archived bool    `json:"a"`
}

func newActivityListeningSnapshot(days map[string]float64, at time.Time) model.ActivityListeningSnapshot {
	day := SectDayKey(at)
	return model.ActivityListeningSnapshot{BaselineDay: day, BaselineSeconds: dailyListeningCreditSeconds(day, days[day], at), FetchedAt: &at}
}

// Activities retain only their own date window. Daily elapsed caps, retained
// decreases and archived dates follow ordinary daily credit. At midnight the
// last saved value closes the old day, even if today's response omits it.
func advanceActivityListeningDays(days map[string]float64, requestedAt, capAt, start time.Time, savedSeconds float64, snapshot *model.ActivityListeningSnapshot) (float64, error) {
	rebased := snapshot.BaselineDay == ""
	if rebased {
		// An old cumulative baseline cannot be converted into a daily baseline.
		// Preserve published progress and measure only future growth from now on.
		baseline := newActivityListeningSnapshot(days, capAt)
		snapshot.BaselineDay, snapshot.BaselineSeconds = baseline.BaselineDay, baseline.BaselineSeconds
		snapshot.CarriedSeconds = savedSeconds
	}
	if !validDailyListeningDayKey(snapshot.BaselineDay) || snapshot.BaselineDay > SectDayKey(capAt) {
		return 0, fmt.Errorf("ACTIVITY_DAILY_BASELINE_INVALID")
	}
	// Earlier versions stored an uncapped day baseline. Adopt the daily clock
	// limit at entry without importing any account-wide playback history.
	if !rebased && snapshot.DailyInputJSON == "" {
		snapshot.BaselineSeconds = dailyListeningCreditSeconds(snapshot.BaselineDay, snapshot.BaselineSeconds, start)
	}
	inputs, err := decodeActivityDailyListeningInputs(snapshot, SectDayKey(capAt))
	if err != nil {
		return 0, err
	}
	if _, ok := inputs[snapshot.BaselineDay]; !ok {
		inputs[snapshot.BaselineDay] = activityDailyListeningInput{Seconds: snapshot.BaselineSeconds}
	}
	for day, input := range inputs {
		if day < SectDayKey(requestedAt) && day <= SectDayKey(capAt) {
			if _, hasClosingSample := days[day]; !hasClosingSample {
				input.Archived = true
				inputs[day] = input
			}
		}
	}
	for day, raw := range days {
		if day < snapshot.BaselineDay || day > SectDayKey(capAt) {
			continue
		}
		old := inputs[day]
		if old.Archived {
			continue
		}
		inputs[day] = activityDailyListeningInput{
			Seconds: dailyListeningCreditSeconds(day, math.Max(raw, old.Seconds), capAt), Archived: day < SectDayKey(requestedAt),
		}
	}
	seconds := 0.0
	for day, input := range inputs {
		seconds += dailyListeningCreditSeconds(day, input.Seconds, capAt)
	}
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return 0, err
	}
	snapshot.DailyInputJSON = string(encoded)
	return math.Max(savedSeconds, math.Max(0, snapshot.CarriedSeconds+seconds-snapshot.BaselineSeconds)), nil
}

func decodeActivityDailyListeningInputs(snapshot *model.ActivityListeningSnapshot, lastDay string) (map[string]activityDailyListeningInput, error) {
	inputs := make(map[string]activityDailyListeningInput)
	if snapshot.DailyInputJSON != "" {
		if err := json.Unmarshal([]byte(snapshot.DailyInputJSON), &inputs); err != nil || inputs == nil {
			return nil, fmt.Errorf("ACTIVITY_DAILY_INPUT_INVALID")
		}
	}
	for day, input := range inputs {
		if !validDailyListeningDayKey(day) || input.Seconds < 0 || math.IsNaN(input.Seconds) || math.IsInf(input.Seconds, 0) || day < snapshot.BaselineDay || day > lastDay {
			return nil, fmt.Errorf("ACTIVITY_DAILY_INPUT_INVALID")
		}
	}
	return inputs, nil
}

func validateActivityFinalDailyInput(days map[string]float64, snapshot model.ActivityListeningSnapshot) error {
	var inputs map[string]activityDailyListeningInput
	if err := json.Unmarshal([]byte(snapshot.DailyInputJSON), &inputs); err != nil {
		return err
	}
	for day, input := range inputs {
		// Missing dates are unknown, not zero. Previously observed, unarchived
		// dates still need a closing sample; archived dates are already frozen.
		if _, present := days[day]; !present && !input.Archived && input.Seconds > 0 {
			return fmt.Errorf("ACTIVITY_FINAL_DAY_MISSING: %s", day)
		}
	}
	return nil
}

func inActivityClosingSampleWindow(cutoff, now time.Time) bool {
	return !now.Before(cutoff.Add(-activityClosingSampleLead)) && now.Before(cutoff)
}

func activityLiveSampleDue(last, closing *time.Time, cutoff, now time.Time) bool {
	if inActivityClosingSampleWindow(cutoff, now) {
		return closing == nil || !inActivityClosingSampleWindow(cutoff, *closing)
	}
	return last == nil || !listeningTimestampFresh(*last, now, activityLiveListeningInterval)
}

// Persist the closing result before payout so recovery reuses the same input.
func captureActivityListeningSnapshot(table, eventTable, eventColumn, eventID string, id uint, absID string,
	start, cutoff, now time.Time, savedSeconds float64,
	snapshot *model.ActivityListeningSnapshot, final bool) (float64, error) {
	if snapshot.Finalized {
		return snapshot.Seconds, nil
	}
	status := "active"
	if final {
		status = "settling"
	}
	row := func() *gorm.DB {
		return storage.DB.Table(table).Where("id = ? AND abs_user_id = ? AND listening_snapshot_finalized = ?", id, absID, false).
			Where(fmt.Sprintf("EXISTS (SELECT 1 FROM %s WHERE %s = ? AND status = ?)", eventTable, eventColumn), eventID, status)
	}
	next := *snapshot
	seconds, changed, sampleErr := sampleActivityListeningSnapshot(eventTable+":"+eventID, id, absID, start, cutoff, now, savedSeconds,
		&next, final, 0, advanceActivityListeningDays)
	if !changed {
		return seconds, sampleErr
	}
	res := row().Updates(map[string]any{"listening_snapshot_seconds": seconds, "listening_snapshot_fetched_at": next.FetchedAt, "listening_snapshot_finalized": next.Finalized,
		"listening_snapshot_baseline_day": next.BaselineDay, "listening_snapshot_baseline_seconds": next.BaselineSeconds,
		"listening_snapshot_carried_seconds": next.CarriedSeconds, "listening_snapshot_daily_input_json": next.DailyInputJSON,
		"listening_snapshot_final_attempts": next.FinalAttempts, "listening_snapshot_final_attempted_at": next.FinalAttemptedAt,
		"listening_snapshot_final_next_retry_at": next.FinalNextRetryAt, "listening_snapshot_final_last_error": next.FinalLastError,
		"listening_snapshot_final_fallback_reason": next.FinalFallbackReason})
	if res.Error != nil {
		return 0, res.Error
	}
	if res.RowsAffected != 1 {
		return 0, fmt.Errorf("ACTIVITY_SNAPSHOT_STATE_CHANGED")
	}
	*snapshot = next
	if sampleErr != nil {
		return 0, sampleErr
	}
	return seconds, nil
}

// Live sampling closes at the activity deadline. Retreats additionally have
// a bounded final retry window and save the resulting daily bonus separately.
func sampleActivityListeningSnapshot(group string, id uint, absID string, start, cutoff, now time.Time, savedSeconds float64,
	snapshot *model.ActivityListeningSnapshot, final bool, retryFor time.Duration,
	project func(map[string]float64, time.Time, time.Time, time.Time, float64, *model.ActivityListeningSnapshot) (float64, error)) (float64, bool, error) {
	if snapshot.Finalized {
		return snapshot.Seconds, false, nil
	}
	if !final && !time.Now().Before(cutoff) {
		return 0, false, fmt.Errorf("ACTIVITY_WINDOW_CLOSED")
	}
	seconds := math.Max(0, math.Max(savedSeconds, snapshot.Seconds))
	limit := math.Max(0, cutoff.Sub(start).Seconds())
	retryFinal := retryFor > 0
	deadline := cutoff.Add(retryFor)
	// A cutoff at exactly midnight belongs to the day that just ended.
	cutoffDay := SectDayKey(cutoff.Add(-time.Nanosecond))
	dayClosed := final && SectDayKey(now) > cutoffDay
	if final && retryFinal && !dayClosed && now.Before(deadline) && snapshot.FinalNextRetryAt != nil && now.Before(*snapshot.FinalNextRetryAt) {
		return 0, false, ErrActivitySnapshotPending
	}
	next := *snapshot
	finalized := false
	priority, wait := listeningRequestLive, min(listeningQueryWait, time.Until(cutoff))
	if final {
		priority, wait = listeningRequestFinal, min(5*time.Second, time.Until(deadline))
	} else if inActivityClosingSampleWindow(cutoff, time.Now()) {
		priority, wait = listeningRequestFinal, min(5*time.Second, time.Until(cutoff))
	}
	shouldFetch := !final || (retryFinal && !dayClosed && now.Before(deadline))
	failure := ""
	if final && !retryFinal && snapshot.FetchedAt != nil && snapshot.FetchedAt.After(cutoff) {
		// Older versions could publish a response received after the cutoff.
		// Its published progress cannot reconstruct an earlier observation.
		seconds, failure = 0, "late_saved_sample"
	}
	finishedAt := now
	if shouldFetch {
		waitingAt := time.Now()
		request := listeningDaySampleRequest{
			AbsUserID: absID, Priority: priority, Group: group, QueueWait: wait,
			NotBefore: start, Before: cutoff,
		}
		if final {
			next.FinalAttempts++
			next.FinalAttemptedAt = &waitingAt
			request.Day = cutoffDay
			request.NotBefore = minTime(waitingAt, cutoff)
			request.Before = minTime(deadline, sectStartOfDay(cutoff.Add(-time.Nanosecond)).AddDate(0, 0, 1))
		}
		sample, fetchErr := sampleListeningDay(request)
		var waitDuration, requestDuration time.Duration
		if sample.RequestedAt.IsZero() {
			waitDuration = time.Since(waitingAt)
		} else {
			waitDuration = max(0, sample.RequestedAt.Sub(waitingAt))
			requestDuration = sample.CompletedAt.Sub(sample.RequestedAt)
		}
		switch {
		case errors.Is(fetchErr, errListeningSampleWindow):
			failure = "deadline_exceeded"
			if final && SectDayKey(time.Now()) > cutoffDay {
				failure = "day_closed"
			}
		case errors.Is(fetchErr, errListeningSampleCapacity):
			failure = "capacity_timeout"
		case fetchErr != nil:
			failure = "abs_request_failed"
			log.Printf("活动听书读取失败: event=%s participant=%d err=%s", textfmt.FormatPlainValue(group), id, textfmt.FormatPlainError(fetchErr))
		case (!final && !sample.CompletedAt.Before(cutoff)) || (final && !sample.CompletedAt.Before(request.Before)):
			failure = "deadline_exceeded"
		default:
			capAt := minTime(sample.CompletedAt, cutoff)
			days := map[string]float64{sample.Day: sample.Seconds}
			projected := next
			var err error
			seconds, err = project(days, sample.RequestedAt, capAt, start, seconds, &projected)
			if err == nil && final {
				err = validateActivityFinalDailyInput(days, projected)
			}
			if err != nil {
				failure = "invalid_input"
				log.Printf("活动听书校验失败: event=%s participant=%d err=%s", textfmt.FormatPlainValue(group), id, textfmt.FormatPlainError(err))
				seconds = math.Max(0, math.Max(savedSeconds, snapshot.Seconds))
			} else {
				next = projected
				next.FetchedAt = &sample.CompletedAt
				if !final {
					limit = max(0, sample.CompletedAt.Sub(start).Seconds())
				}
				finalized = final
			}
		}
		finishedAt = time.Now()
		result := failure
		if result == "" {
			result = "success"
		}
		log.Printf("活动听书同步: event=%s participant=%d final=%t wait_ms=%d request_ms=%d result=%s attempts=%d",
			textfmt.FormatPlainValue(group), id, final, waitDuration.Milliseconds(), requestDuration.Milliseconds(),
			textfmt.FormatPlainValue(result), next.FinalAttempts)
		if !final && failure != "" {
			return 0, false, fmt.Errorf("ACTIVITY_REFRESH_FAILED: %s", failure)
		}
	}
	if final {
		dayClosed = dayClosed || SectDayKey(finishedAt) > cutoffDay
		if finalized {
			next.FinalLastError, next.FinalFallbackReason = "", ""
			next.FinalNextRetryAt = nil
		} else if retryFinal && !dayClosed && now.Before(deadline) && finishedAt.Before(deadline) {
			next.FinalLastError = failure
			retryAt := minTime(finishedAt.Add(activityFinalRetryInterval), deadline)
			next.FinalNextRetryAt = &retryAt
		} else {
			finalized = true
			switch {
			case failure == "late_saved_sample":
				next.FinalLastError, next.FinalFallbackReason = failure, failure
			case !retryFinal && snapshot.FetchedAt != nil && !snapshot.FetchedAt.Before(cutoff.Add(-activityClosingSampleLead)) && !snapshot.FetchedAt.After(cutoff):
				next.FinalLastError, next.FinalFallbackReason = "", ""
			case dayClosed:
				next.FinalLastError, next.FinalFallbackReason = "day_closed", "day_closed"
			case !retryFinal:
				next.FinalLastError, next.FinalFallbackReason = "", "no_preclose_sample"
			default:
				if failure != "" {
					next.FinalLastError = failure
				}
				next.FinalFallbackReason = next.FinalLastError
				if next.FinalFallbackReason == "" {
					next.FinalFallbackReason = "deadline_exceeded"
				}
			}
			next.FinalNextRetryAt = nil
			if next.FinalFallbackReason != "" {
				log.Printf("活动按已保存进度结算: event=%s participant=%d seconds=%.0f reason=%s attempts=%d",
					textfmt.FormatPlainValue(group), id, seconds, textfmt.FormatPlainValue(next.FinalFallbackReason), next.FinalAttempts)
			}
		}
	}
	seconds = math.Min(seconds, limit)
	next.Seconds, next.Finalized = seconds, finalized
	*snapshot = next
	if final && !finalized {
		return seconds, true, ErrActivitySnapshotPending
	}
	return seconds, true, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func activityListeningSnapshotNotice(snapshot model.ActivityListeningSnapshot) string {
	notice := ""
	if snapshot.FetchedAt != nil {
		notice = "\n听书采样时间：" + textfmt.Copyable(snapshot.FetchedAt.In(storage.DailyOperationsLocation).Format("01-02 15:04:05")) + "（北京时间）"
	}
	if snapshot.FinalFallbackReason != "" {
		reason := "最终同步时限已到"
		switch snapshot.FinalFallbackReason {
		case "capacity_timeout":
			reason = "同步排队超时"
		case "abs_request_failed":
			reason = "ABS 读取失败"
		case "invalid_input":
			reason = "统计数据校验失败"
		case "late_saved_sample":
			reason = "旧快照超过活动截止时间"
		case "no_preclose_sample":
			reason = "未取得截止前最后一轮听书样本"
		case "day_closed":
			reason = "活动截止日已结束"
		case "final_sample_interrupted":
			reason = "最终采样中断"
		}
		notice += "\n⚠️ 最终同步未成功，本次按最近保存的进度结算（" + reason + "）。"
	} else if !snapshot.Finalized && snapshot.FinalNextRetryAt != nil {
		notice += "\n⏳ 最终同步尚未成功，正在等待后台重试。"
	}
	if snapshot.FinalAttempts > 0 {
		notice += "\n最终同步尝试：" + textfmt.Copyable(fmt.Sprint(snapshot.FinalAttempts)) + " 次"
	}
	return notice
}
