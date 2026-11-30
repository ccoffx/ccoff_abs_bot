package game

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

const leaderboardBookBatchSize = 50
const (
	leaderboardBookRetryInterval = 5 * time.Minute
	leaderboardBookFirstDelay    = 30 * time.Minute
	leaderboardBookRefreshHour   = 7
	leaderboardBookPublishHour   = 8
)

const leaderboardBookWindow = `WITH RECURSIVE days(day_key) AS (
    SELECT @start WHERE @start < @end
    UNION ALL SELECT date(day_key, '+1 day') FROM days WHERE date(day_key, '+1 day') < @end
), accounts(abs_user_id) AS (
    SELECT DISTINCT abs_user_id FROM users WHERE deleted_at IS NULL AND abs_user_id <> ''
)`

var leaderboardBookCollectionMu sync.Mutex

type leaderboardBookJob struct {
	DayKey    string
	AbsUserID string
}

func RunLeaderboardBookCollector() {
	for {
		if err := collectLeaderboardBookDays(time.Now()); err != nil {
			log.Printf("热门书单每日采集未完成: %s", textfmt.FormatPlainError(err))
		}
		time.Sleep(time.Minute)
	}
}

func collectLeaderboardBookDays(now time.Time) error {
	if storage.DB == nil || abs.DefaultClient == nil || !leaderboardBookCollectionMu.TryLock() {
		return nil
	}
	defer leaderboardBookCollectionMu.Unlock()
	local := now.In(leaderboardLocation)
	start, _ := leaderboardBookDates("monthly", local)
	yesterday, today := leaderboardBookDates("daily", local)
	midnight := sectStartOfDay(local)
	refreshAt := midnight.Add(leaderboardBookRefreshHour * time.Hour)
	publishAt := midnight.Add(leaderboardBookPublishHour * time.Hour)
	var jobs []leaderboardBookJob
	if err := storage.DB.Raw(leaderboardBookWindow+`
SELECT days.day_key, accounts.abs_user_id
  FROM days CROSS JOIN accounts
  LEFT JOIN leaderboard_book_days AS snapshot ON snapshot.day_key = days.day_key AND snapshot.abs_user_id = accounts.abs_user_id
 WHERE (days.day_key <> @yesterday OR @collect_yesterday)
   AND (snapshot.attempted_at IS NULL OR snapshot.attempted_at <= @retry)
   AND (snapshot.completed_at IS NULL OR
        (@refresh_yesterday AND days.day_key = @yesterday AND snapshot.attempted_at < @refresh_at))
 ORDER BY CASE WHEN days.day_key = @yesterday THEN 0 WHEN snapshot.attempted_at IS NULL THEN 1 ELSE 2 END,
          snapshot.attempted_at, days.day_key DESC, accounts.abs_user_id
 LIMIT @batch`, map[string]any{
		"start": start, "end": today, "yesterday": yesterday, "retry": now.UTC().Add(-leaderboardBookRetryInterval), "batch": leaderboardBookBatchSize,
		"collect_yesterday": !local.Before(midnight.Add(leaderboardBookFirstDelay)),
		"refresh_yesterday": !local.Before(refreshAt) && local.Before(publishAt),
		"refresh_at":        refreshAt.UTC(),
	}).Scan(&jobs).Error; err != nil {
		return err
	}
	return errors.Join(runListeningSyncBatch(len(jobs), func(index int) error {
		return collectLeaderboardBookDay(storage.DB, abs.DefaultClient, jobs[index], now)
	})...)
}

// RecollectLeaderboardBookDay replaces snapshots for a single past day.
func RecollectLeaderboardBookDay(db *gorm.DB, client *abs.AbsClient, day string, now time.Time) error {
	if !validDailyListeningDayKey(day) || day >= SectDayKey(now) {
		return fmt.Errorf("book recollection requires a past Beijing date in YYYY-MM-DD format")
	}
	var accounts []string
	if err := db.Model(&model.User{}).Distinct("abs_user_id").Where("abs_user_id <> ''").
		Order("abs_user_id").Pluck("abs_user_id", &accounts).Error; err != nil {
		return err
	}
	return errors.Join(runListeningSyncBatch(len(accounts), func(i int) error {
		return collectLeaderboardBookDay(db, client, leaderboardBookJob{DayKey: day, AbsUserID: accounts[i]}, now)
	})...)
}

func collectLeaderboardBookDay(db *gorm.DB, client *abs.AbsClient, job leaderboardBookJob, now time.Time) error {
	day, err := time.Parse(time.DateOnly, job.DayKey)
	if err != nil {
		return err
	}
	books, invalid, err := fetchLeaderboardBookStats(client, job.AbsUserID, job.DayKey, day.AddDate(0, 0, 1).Format(time.DateOnly))
	snapshot := model.LeaderboardBookDay{DayKey: job.DayKey, AbsUserID: job.AbsUserID, AttemptedAt: now.UTC(), InvalidSessions: invalid}
	if err == nil {
		err = replaceLeaderboardBookDay(db, snapshot, books)
	}
	if err == nil {
		return nil
	}
	writeErr := db.Clauses(clause.OnConflict{
		DoUpdates: clause.AssignmentColumns([]string{"attempted_at"}),
		Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "leaderboard_book_days.attempted_at <= excluded.attempted_at"}}},
	}).Create(&snapshot).Error
	return fmt.Errorf("day=%s: %w", job.DayKey, errors.Join(err, writeErr))
}

func replaceLeaderboardBookDay(db *gorm.DB, snapshot model.LeaderboardBookDay, books map[string]*BookStat) error {
	snapshot.CompletedAt = &snapshot.AttemptedAt
	entries := make([]model.LeaderboardBookDayEntry, 0, len(books))
	for title, stats := range books {
		entries = append(entries, model.LeaderboardBookDayEntry{
			DayKey: snapshot.DayKey, AbsUserID: snapshot.AbsUserID, Title: title, ListenCount: stats.ListenCount, TotalTime: stats.TotalTime,
		})
	}
	return db.Transaction(func(tx *gorm.DB) error {
		// A manual run may overlap the scheduler. Claim the date only if this
		// result is newer than the last success, before replacing its entries.
		result := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "day_key"}, {Name: "abs_user_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"attempted_at": gorm.Expr("max(leaderboard_book_days.attempted_at, excluded.attempted_at)"),
				"completed_at": gorm.Expr("excluded.completed_at"), "invalid_sessions": gorm.Expr("excluded.invalid_sessions"),
			}),
			Where: clause.Where{Exprs: []clause.Expression{clause.Expr{
				SQL: "leaderboard_book_days.completed_at IS NULL OR leaderboard_book_days.completed_at <= excluded.completed_at",
			}}},
		}).Create(&snapshot)
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		if err := tx.Where("day_key = ? AND abs_user_id = ?", snapshot.DayKey, snapshot.AbsUserID).Delete(&model.LeaderboardBookDayEntry{}).Error; err != nil {
			return err
		}
		if len(entries) > 0 {
			return tx.CreateInBatches(&entries, 100).Error
		}
		return nil
	})
}

func loadLeaderboardBookTop(start, end string) (books []abs.ListeningBookStat, invalid, missing int, err error) {
	window := map[string]any{"start": start, "end": end}
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw(leaderboardBookWindow+`
SELECT count(DISTINCT days.day_key)
  FROM days CROSS JOIN accounts
  LEFT JOIN leaderboard_book_days AS snapshot ON snapshot.day_key = days.day_key AND snapshot.abs_user_id = accounts.abs_user_id
 WHERE snapshot.completed_at IS NULL`, window).Scan(&missing).Error; err != nil || missing > 0 {
			return err
		}
		if err := tx.Raw(leaderboardBookWindow+`
SELECT coalesce(sum(snapshot.invalid_sessions), 0) FROM leaderboard_book_days AS snapshot
  JOIN accounts ON accounts.abs_user_id = snapshot.abs_user_id
 WHERE snapshot.day_key >= @start AND snapshot.day_key < @end`, window).Scan(&invalid).Error; err != nil {
			return err
		}
		return tx.Raw(leaderboardBookWindow+`
SELECT entry.title, sum(entry.listen_count) AS listen_count, sum(entry.total_time) AS total_time
  FROM leaderboard_book_day_entries AS entry JOIN accounts ON accounts.abs_user_id = entry.abs_user_id
 WHERE entry.day_key >= @start AND entry.day_key < @end
 GROUP BY entry.title ORDER BY listen_count DESC, total_time DESC, entry.title LIMIT 5`, window).Scan(&books).Error
	})
	return
}

func fetchLeaderboardBookStats(client *abs.AbsClient, absUserID, start, end string) (map[string]*BookStat, int, error) {
	const attempts = 3
	path := abs.AbsUserListeningBooksPath(absUserID, start, end)
	for attempt := 1; ; attempt++ {
		body, code, err := func() ([]byte, int, error) {
			if !acquireListeningSyncSlot() {
				return nil, 0, errors.New("LEADERBOARD_BOOK_SYNC_CAPACITY")
			}
			defer releaseListeningSyncSlot()
			return client.SendRequest(http.MethodGet, path, nil)
		}()
		if err == nil && code == http.StatusOK {
			rows, invalid, parseErr := abs.ParseListeningBooks(body)
			if parseErr != nil {
				return nil, 0, fmt.Errorf("decode ABS listening-books: %w", parseErr)
			}
			books := make(map[string]*BookStat, len(rows))
			for _, row := range rows {
				books[row.Title] = &BookStat{ListenCount: row.ListenCount, TotalTime: row.TotalTime}
			}
			return books, invalid, nil
		}
		var networkErr net.Error
		retryable := (errors.As(err, &networkErr) && networkErr.Timeout()) || (code >= 500 && code <= 599)
		if !retryable || attempt == attempts {
			if err != nil {
				return nil, 0, err
			}
			return nil, 0, fmt.Errorf("ABS_LISTENING_BOOKS_STATUS_%d", code)
		}
		time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
	}
}
