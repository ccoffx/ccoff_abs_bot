package game

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func SectWeekStart(t time.Time) time.Time {
	loc := time.FixedZone("CST", 8*3600)
	now := t.In(loc)

	weekday := int(now.Weekday())
	if weekday == 0 {
		weekday = 7
	}

	todayZero := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	return todayZero.AddDate(0, 0, -(weekday - 1))
}

func SectWeekKey(t time.Time) string {
	return SectWeekStart(t).Format("2006-01-02")
}

func querySectWeeklyTaskStatsTx(tx *gorm.DB, sectID int64, now time.Time) (sectWeeklyTaskStats, error) {
	weekStart := SectWeekStart(now)
	weekEnd := weekStart.AddDate(0, 0, 7)
	weekKey := weekStart.Format("2006-01-02")
	weekEndDayKey := weekEnd.Format("2006-01-02")

	stats := sectWeeklyTaskStats{
		WeekKey:   weekKey,
		WeekStart: weekStart,
	}
	if tx == nil || sectID == 0 {
		return stats, nil
	}

	if err := tx.Model(&model.SignInLog{}).
		Joins("JOIN sect_members ON sect_members.user_id = sign_in_logs.user_id AND sect_members.deleted_at IS NULL").
		Where("sect_members.sect_id = ? AND sign_in_logs.sign_date >= ? AND sign_in_logs.sign_date < ?", sectID, weekKey, weekEndDayKey).
		Count(&stats.SignCount).Error; err != nil {
		return sectWeeklyTaskStats{}, err
	}

	// 周目标净修为按落库的 effective_hours 汇总。
	if err := tx.Model(&model.DailyListeningStat{}).
		Joins("JOIN sect_members ON sect_members.user_id = daily_listening_stats.user_id AND sect_members.deleted_at IS NULL").
		Where("sect_members.sect_id = ? AND daily_listening_stats.day_key >= ? AND daily_listening_stats.day_key < ?", sectID, weekKey, weekEndDayKey).
		Select("COALESCE(SUM(daily_listening_stats.effective_hours), 0)").
		Scan(&stats.ListenHours).Error; err != nil {
		return sectWeeklyTaskStats{}, err
	}

	if err := tx.Model(&model.SectDailyTaskClaim{}).
		Where("sect_id = ? AND day_key >= ? AND day_key < ?", sectID, weekKey, weekEndDayKey).
		Count(&stats.TaskClaimCount).Error; err != nil {
		return sectWeeklyTaskStats{}, err
	}

	return stats, nil
}

func querySectWeeklyTaskStats(sectID int64, now time.Time) (sectWeeklyTaskStats, error) {
	return querySectWeeklyTaskStatsTx(storage.DB, sectID, now)
}

func calculateSectWeeklyTaskReward(signCount int64, listenHours float64, taskClaimCount int64) sectWeeklyTaskReward {
	achievedCount := 0
	if signCount >= SectWeeklySignTarget {
		achievedCount++
	}
	if listenHours+0.000001 >= SectWeeklyListenHourTarget {
		achievedCount++
	}
	if taskClaimCount >= SectWeeklyTaskTarget {
		achievedCount++
	}

	reward := sectWeeklyTaskReward{AchievedCount: achievedCount}
	switch achievedCount {
	case 1:
		reward.BaseFunds = 50
		reward.BasePrestige = 20
	case 2:
		reward.BaseFunds = 120
		reward.BasePrestige = 50
	case 3:
		reward.BaseFunds = 250
		reward.BasePrestige = 100
	default:
		return reward
	}

	reward.ExcessPercentTotal =
		sectWeeklyTaskExcessPercent(float64(signCount), float64(SectWeeklySignTarget)) +
			sectWeeklyTaskExcessPercent(listenHours, float64(SectWeeklyListenHourTarget)) +
			sectWeeklyTaskExcessPercent(float64(taskClaimCount), float64(SectWeeklyTaskTarget))
	reward.ExcessFunds = int(math.Floor(float64(reward.ExcessPercentTotal) * sectWeeklyExcessFundsRate))
	reward.ExcessPrestige = int(math.Floor(float64(reward.ExcessPercentTotal) * sectWeeklyExcessPrestigeRate))
	reward.Funds = reward.BaseFunds + reward.ExcessFunds
	reward.Prestige = reward.BasePrestige + reward.ExcessPrestige
	return reward
}

func sectWeeklyTaskExcessPercent(actual float64, target float64) int {
	if actual <= target || target <= 0 {
		return 0
	}
	percent := int(math.Floor((actual/target - 1.0) * 100.0))
	if percent < 0 {
		return 0
	}
	if percent > sectWeeklyExcessPercentCap {
		return sectWeeklyExcessPercentCap
	}
	return percent
}

func getSectDailyTaskStatuses(userID int64, sectID int64, now time.Time) ([]sectDailyTaskStatus, error) {
	listenHoursOverride := (*float64)(nil)

	if hours, ok := GetTodaySectListeningHoursFromCache(userID, now); ok {
		listenHoursOverride = &hours
	}

	return getSectDailyTaskStatusesTx(storage.DB, userID, sectID, now, listenHoursOverride)
}

func getSectDailyTaskStatusesTx(
	tx *gorm.DB,
	userID int64,
	sectID int64,
	now time.Time,
	listenHoursOverride *float64,
) ([]sectDailyTaskStatus, error) {
	if tx == nil {
		tx = storage.DB
	}

	dayKey := SectDayKey(now)
	startOfDay, endOfDay := sectDayRange(now)

	var signCount int64
	if err := tx.Model(&model.SignInLog{}).
		Where("user_id = ? AND sign_date = ?", userID, dayKey).
		Count(&signCount).Error; err != nil {
		return nil, err
	}

	var listenHours float64
	if listenHoursOverride != nil {
		listenHours = *listenHoursOverride
	}

	var donatePoints int
	if err := tx.Model(&model.SectContributionLog{}).
		Where("sect_id = ? AND user_id = ? AND ref_type = ? AND created_at >= ? AND created_at < ?", sectID, userID, "sect_donate", startOfDay, endOfDay).
		Select("COALESCE(SUM(delta), 0)").
		Scan(&donatePoints).Error; err != nil {
		return nil, err
	}

	signStatus := "未完成"
	if signCount > 0 {
		signStatus = "已完成"
	}

	listenCompleted := listenHours+0.000001 >= 1
	listenProgressHours := listenHours
	if listenCompleted && listenProgressHours < 1 {
		listenProgressHours = 1
	}

	listenStatus := fmt.Sprintf("%.2f/1.00", listenProgressHours)
	if listenCompleted {
		listenStatus = "已完成"
	}

	donateStatus := fmt.Sprintf("%d/%d", donatePoints, sectDailyTaskDonateTarget)
	if donatePoints >= sectDailyTaskDonateTarget {
		donateStatus = "已完成"
	}

	return []sectDailyTaskStatus{
		{
			Key:          sectTaskSignIn,
			Name:         "今日签到",
			Completed:    signCount > 0,
			ProgressText: signStatus,
		},
		{
			Key:          sectTaskListen,
			Name:         "今日净修为 +1 小时",
			Completed:    listenCompleted,
			ProgressText: listenStatus,
		},
		{
			Key:          sectTaskDonate,
			Name:         fmt.Sprintf("今日捐献 %d 积分", sectDailyTaskDonateTarget),
			Completed:    donatePoints >= sectDailyTaskDonateTarget,
			ProgressText: donateStatus,
		},
	}, nil
}

func countCompletedSectDailyTasks(tasks []sectDailyTaskStatus) int {
	count := 0
	for _, task := range tasks {
		if task.Completed {
			count++
		}
	}
	return count
}

func getCompletedSectDailyTaskNames(tasks []sectDailyTaskStatus) []string {
	names := make([]string, 0)
	for _, task := range tasks {
		if task.Completed {
			names = append(names, task.Name)
		}
	}
	return names
}

func getIncompleteSectDailyTaskSummaries(tasks []sectDailyTaskStatus) []string {
	items := make([]string, 0)
	for _, task := range tasks {
		if task.Completed {
			continue
		}
		progress := strings.TrimSpace(task.ProgressText)
		if progress == "" {
			items = append(items, task.Name)
			continue
		}
		items = append(items, fmt.Sprintf("%s\uff08%s\uff09", task.Name, progress))
	}
	return items
}

func sectDailyTaskIncompleteText(incomplete []string) string {
	if len(incomplete) == 0 {
		return "宗门每日任务尚未完成，请稍后再试。"
	}
	var b strings.Builder
	b.WriteString("宗门每日任务尚未完成：")
	for _, item := range incomplete {
		b.WriteString("\n- ")
		b.WriteString(item)
	}
	return b.String()
}

func sectClaimExistsForDay(dayKey string, userID int64) (bool, error) {
	if userID <= 0 || dayKey == "" {
		return false, fmt.Errorf("INVALID_SECT_DAILY_TASK_CLAIM_CHECK")
	}
	var claim model.SectDailyTaskClaim
	if err := storage.DB.Where("user_id = ? AND day_key = ?", userID, dayKey).First(&claim).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func sectWeeklySettlementExists(sectID int64, weekKey string) (bool, error) {
	if sectID <= 0 || weekKey == "" {
		return false, fmt.Errorf("INVALID_SECT_WEEKLY_SETTLEMENT_CHECK")
	}
	var settlement model.SectWeeklyTaskSettlement
	if err := storage.DB.Where("sect_id = ? AND week_key = ?", sectID, weekKey).First(&settlement).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
