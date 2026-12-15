package game

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func cappedListeningSeconds(seconds float64) float64 {
	if seconds <= 0 {
		return 0
	}
	if seconds > sectMaxRawListeningSecondsPerDay {
		return sectMaxRawListeningSecondsPerDay
	}
	return seconds
}

func buildOfficialDailyListeningRecords(userID int64, absUserID string, days map[string]float64, fetchedAt, recordedAt time.Time) []model.DailyListeningStat {
	if userID == 0 {
		return nil
	}
	if fetchedAt.IsZero() {
		fetchedAt = time.Now()
	}
	if recordedAt.IsZero() {
		recordedAt = fetchedAt
	}

	// Retain the official/cross-day corrected total independently of creditable
	// playback. Session validation can restrict this budget, never create more.
	rawOfficialByDay := make(map[string]float64, len(days)+1)
	daySet := make(map[string]bool, len(days)+1)
	// A request started before midnight may already contain the next day's data.
	// Keep request start for ordering, but use the write date for calendar limits.
	todayKey := SectDayKey(recordedAt)
	for dayKey, rawSeconds := range days {
		dayKey = strings.TrimSpace(dayKey)
		if !validDailyListeningDayKey(dayKey) || dayKey > todayKey {
			continue
		}
		rawOfficialByDay[dayKey] = abs.PositiveListeningSeconds(rawSeconds)
		daySet[dayKey] = true
	}

	// A successful payload with a present days object is authoritative for today
	// even when today's key is absent. Persist zero so cached totals match ABS.
	if days != nil {
		if _, ok := rawOfficialByDay[todayKey]; !ok {
			rawOfficialByDay[todayKey] = 0
		}
		daySet[todayKey] = true
	}

	records := make([]model.DailyListeningStat, 0, len(daySet))
	for dayKey := range daySet {
		records = append(records, newOfficialDailyListeningRecord(userID, absUserID, dayKey, rawOfficialByDay[dayKey], fetchedAt, recordedAt))
	}
	return records
}

func newOfficialDailyListeningRecord(userID int64, absUserID, day string, rawSeconds float64, fetchedAt, recordedAt time.Time) model.DailyListeningStat {
	cappedSeconds := dailyListeningCreditSeconds(day, rawSeconds, recordedAt)
	return model.DailyListeningStat{
		UserID:             userID,
		AbsUserID:          strings.TrimSpace(absUserID),
		DayKey:             day,
		RawSeconds:         rawSeconds,
		OfficialRawSeconds: rawSeconds,
		CappedSeconds:      cappedSeconds,
		EffectiveHours:     calculateSectEffectiveHoursFromSeconds(cappedSeconds),
		LastFetchedAt:      fetchedAt,
		Source:             "abs_days",
		FetchStatus:        "ok",
		RefreshReason:      "abs_refresh",
	}
}

func getTodayDailyListeningStat(userID int64, now time.Time) (model.DailyListeningStat, bool) {
	stat, ok, err := GetTodayDailyListeningStatChecked(userID, now)
	if err != nil {
		return model.DailyListeningStat{}, false
	}
	return stat, ok
}

// Match the current binding in the same SQL snapshot as the daily row.
const currentListeningBindingSQL = `EXISTS (SELECT 1 FROM users WHERE users.telegram_id = ?
 AND users.deleted_at IS NULL AND TRIM(users.abs_user_id) <> ''
 AND users.abs_user_id = daily_listening_stats.abs_user_id)`

func GetTodayDailyListeningStatChecked(userID int64, now time.Time) (model.DailyListeningStat, bool, error) {
	if storage.DB == nil {
		return model.DailyListeningStat{}, false, fmt.Errorf("DB_NOT_READY")
	}

	var stat model.DailyListeningStat
	if err := storage.DB.
		Where("user_id = ? AND day_key = ?", userID, SectDayKey(now)).
		Where(currentListeningBindingSQL, userID).
		First(&stat).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.DailyListeningStat{}, false, nil
		}
		return model.DailyListeningStat{}, false, err
	}

	return stat, true, nil
}

func GetTodaySectListeningHoursFromCache(userID int64, now time.Time) (float64, bool) {
	stat, ok := getTodayDailyListeningStat(userID, now)
	if !ok {
		return 0, false
	}
	return stat.EffectiveHours + ActiveSectCaveRetreatBonusHours(userID, now), true
}

func freshTodaySectListeningHoursFromCache(userID int64, now time.Time) (float64, bool) {
	if storage.DB == nil {
		return 0, false
	}
	var user model.User
	if err := storage.DB.Select("abs_user_id").Where("telegram_id = ?", userID).First(&user).Error; err != nil {
		return 0, false
	}
	if strings.TrimSpace(user.AbsUserID) == "" {
		return 0, false
	}
	if _, ok := cachedDailyListeningDaysWithinTTL(userID, user.AbsUserID, now); !ok {
		return 0, false
	}
	return GetTodaySectListeningHoursFromCache(userID, now)
}

// dailyListeningABSFetchMinInterval 限制同一用户连续两次真实 ABS 拉取的间隔。
// 宗门任务、领奖等消息路径会按需刷新今日净修为；若 10 分钟内已有当日官方数据，
// 直接复用缓存，避免每次点击都同步打 ABS（最多 1 次按日统计）。
const dailyListeningABSFetchMinInterval = ListeningMaxAge

// sectTaskViewMemberRefreshLimit 限制宗门任务整体页单次刷新的成员上限，
// 避免宗主/长老每次打开页面都同步拉取全宗门成员的 ABS 数据。
const sectTaskViewMemberRefreshLimit = 20

// cachedDailyListeningDaysWithinTTL 在当日官方 ABS 数据足够新鲜时返回缓存，
// 只含今日一条（当前所有调用方都只需要今日值），未命中返回 nil。
func cachedDailyListeningDaysWithinTTL(userID int64, absUserID string, now time.Time) (map[string]float64, bool) {
	if storage.DB == nil || userID == 0 {
		return nil, false
	}
	var stat model.DailyListeningStat
	if err := storage.DB.Where("user_id = ? AND abs_user_id = ? AND day_key = ?", userID, strings.TrimSpace(absUserID), SectDayKey(now)).
		Where("EXISTS (SELECT 1 FROM users WHERE users.telegram_id = ? AND users.abs_user_id = ? AND users.deleted_at IS NULL)", userID, strings.TrimSpace(absUserID)).
		First(&stat).Error; err != nil {
		return nil, false
	}
	if !listeningDailyTimestampFresh(stat.LastFetchedAt, now, dailyListeningABSFetchMinInterval) {
		return nil, false
	}
	return map[string]float64{SectDayKey(now): stat.CappedSeconds}, true
}

func RefreshDailyListeningStatsFromABS(userID int64, absUserID string) (map[string]float64, bool) {
	return refreshDailyListeningStatsFromABS(userID, absUserID, false)
}

func refreshDailyListeningStatsFromABS(userID int64, absUserID string, force bool) (map[string]float64, bool) {
	waitStarted := time.Now()
	listeningRefreshMu.RLock()
	defer listeningRefreshMu.RUnlock()
	if waited := time.Since(waitStarted); waited >= time.Second {
		logDailyListeningDiagnostic("refresh_wait", userID, absUserID, map[string]any{"lock_wait_ms": waited.Milliseconds()})
	}
	return refreshDailyListeningStatsFromABSUnlocked(userID, absUserID, force)
}

// Callers must hold listeningRefreshMu for the entire fetch and write.
func refreshDailyListeningStatsFromABSUnlocked(userID int64, absUserID string, force bool) (map[string]float64, bool) {
	started := time.Now()
	day := SectDayKey(started)
	_, end := sectDayRange(started)
	if !force {
		if days, ok := cachedDailyListeningDaysWithinTTL(userID, absUserID, started); ok {
			logDailyListeningRefresh(userID, absUserID, false, started, time.Time{}, 0, 0, "cache_hit", "")
			return days, true
		}
	}
	result := coalesceListeningFetch(dailyListeningFetchKey(userID, absUserID, day), func() listeningFetchResult {
		days, ok := fetchDailyListeningStatsFromABSUnlocked(userID, absUserID, day, end, true, listeningQueryWait)
		return listeningFetchResult{days: days, ok: ok}
	})
	// A caller may adjust its returned map; never share mutable maps between
	// foreground and scheduled consumers of the same network response.
	var days map[string]float64
	if result.days != nil {
		days = make(map[string]float64, len(result.days))
		for day, seconds := range result.days {
			days[day] = seconds
		}
	}
	return days, result.ok
}

func fetchDailyListeningStatsFromABSUnlocked(userID int64, absUserID, day string, end time.Time, force bool, wait time.Duration) (map[string]float64, bool) {
	startedAt := time.Now()
	outcome, failure := "not_ready", ""
	statusCode := 0
	var statsDuration time.Duration
	var fetchedAt time.Time
	defer func() {
		logDailyListeningRefresh(userID, absUserID, force, startedAt, fetchedAt, statsDuration, statusCode, outcome, failure)
	}()
	if storage.DB == nil || abs.DefaultClient == nil || userID == 0 || strings.TrimSpace(absUserID) == "" {
		return nil, false
	}

	if !force && SectDayKey(startedAt) == day {
		if days, ok := cachedDailyListeningDaysWithinTTL(userID, absUserID, startedAt); ok {
			outcome = "cache_hit"
			return days, true
		}
	}

	sample, err := sampleListeningDay(listeningDaySampleRequest{
		AbsUserID: absUserID, Day: day, Before: end,
		Priority: listeningRequestNormal, QueueWait: wait,
	})
	fetchedAt, statusCode = sample.RequestedAt, sample.HTTPStatus
	if !fetchedAt.IsZero() {
		statsDuration = sample.CompletedAt.Sub(fetchedAt)
	}
	if err != nil {
		outcome = "stats_request_failed"
		if statusCode == http.StatusOK && strings.HasPrefix(err.Error(), "ABS_DAILY_") {
			outcome = "stats_parse_failed"
		}
		failure = textfmt.FormatPlainError(err)
		log.Printf("每日听书 ABS 统计读取失败: user=%d abs=%s code=%d err=%s", userID, textfmt.FormatPlainValue(absUserID), statusCode, failure)
		return nil, false
	}

	days, err := recordCurrentListeningDay(userID, absUserID, sample.Seconds, sample.RequestedAt)
	if err != nil {
		outcome, failure = "write_failed", textfmt.FormatPlainError(err)
		return nil, false
	}
	outcome = "updated"
	return days, true
}

func refreshSectMembersDailyListeningStats(sectID int64, limit int) int {
	if storage.DB == nil || abs.DefaultClient == nil || sectID == 0 {
		return 0
	}
	if limit <= 0 {
		limit = 50
	}

	var users []model.User
	if err := storage.DB.Model(&model.User{}).
		Select("users.telegram_id", "users.abs_user_id").
		Joins("JOIN sect_members ON sect_members.user_id = users.telegram_id AND sect_members.deleted_at IS NULL").
		Where("sect_members.sect_id = ? AND users.abs_user_id <> ''", sectID).
		Limit(limit).
		Find(&users).Error; err != nil {
		log.Printf("宗门成员每日听书统计刷新名单读取失败: sect=%d err=%s", sectID, textfmt.FormatPlainError(err))
		return 0
	}

	success := 0
	for _, u := range users {
		if _, ok := refreshDailyListeningStatsFromABS(u.TelegramID, u.AbsUserID, true); ok {
			if _, syncOK := syncCultivationFromDailyListeningStats(u.TelegramID); !syncOK {
				continue
			}
			success++
		}
	}
	return success
}

func getTodaySectListeningHoursFromABS(userID int64, now time.Time) (float64, bool) {
	if !EnsureListeningFresh(userID).Fresh {
		return 0, false
	}
	return GetTodaySectListeningHoursFromCache(userID, now)
}

func sectStartOfDay(t time.Time) time.Time {
	loc := time.FixedZone("CST", 8*3600)
	now := t.In(loc)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
}

func sectDayRange(t time.Time) (time.Time, time.Time) {
	start := sectStartOfDay(t)
	return start, start.AddDate(0, 0, 1)
}
