package game

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func TestLeaderboardBooksRequestsOnlyTheReportWindow(t *testing.T) {
	for _, test := range []struct {
		period, start, end string
	}{
		{"daily", "2026-11-30", "2026-12-01"},
		{"weekly", "2026-11-24", "2026-12-01"},
		{"monthly", "2026-11-01", "2026-12-01"},
	} {
		t.Run(test.period, func(t *testing.T) {
			var requests atomic.Int64
			bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/users/abs1/listening-books" ||
					query.Get("start") != test.start || query.Get("end") != test.end || len(query) != 2 {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				fmt.Fprint(w, `{"books":[{"title":"book","listenCount":6720,"totalTime":403200}],"invalidSessions":2}`)
			})
			now := time.Date(2026, time.November, 30, 16, 0, 0, 0, time.UTC)
			start, end := leaderboardBookDates(test.period, now)
			books, invalid, err := fetchLeaderboardBookStats(abs.DefaultClient, "abs1", start, end)
			if err != nil || requests.Load() != 1 || invalid != 2 || len(books) != 1 || books["book"] == nil ||
				books["book"].ListenCount != 6720 || books["book"].TotalTime != 403200 {
				t.Fatalf("unexpected aggregates: books=%+v invalid=%d requests=%d err=%v", books, invalid, requests.Load(), err)
			}
		})
	}
}

func TestLeaderboardBooksRetriesTemporaryFailure(t *testing.T) {
	var requests atomic.Int64
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"books":[],"invalidSessions":0}`)
	})
	books, invalid, err := fetchLeaderboardBookStats(abs.DefaultClient, "abs1", "2026-11-29", "2026-11-30")
	if err != nil || books == nil || len(books) != 0 || invalid != 0 || requests.Load() != 2 {
		t.Fatalf("books=%+v invalid=%d requests=%d err=%v", books, invalid, requests.Load(), err)
	}
}

func TestLeaderboardBooksRejectsMissingOrInvalidAggregatesWithoutFallback(t *testing.T) {
	for _, test := range []struct {
		name string
		code int
		body string
	}{
		{"missing route", 404, ""},
		{"missing books", 200, `{"invalidSessions":0}`},
		{"missing invalid count", 200, `{"books":[]}`},
		{"invalid seconds", 200, `{"books":[{"title":"book","listenCount":1,"totalTime":-1}],"invalidSessions":0}`},
		{"duplicate title", 200, `{"books":[{"title":"book","listenCount":1,"totalTime":60},{"title":"book","listenCount":1,"totalTime":60}],"invalidSessions":0}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int64
			bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/api/users/abs1/listening-books" {
					t.Errorf("unexpected fallback: %s", r.URL)
				}
				w.WriteHeader(test.code)
				fmt.Fprint(w, test.body)
			})
			books, invalid, err := fetchLeaderboardBookStats(abs.DefaultClient, "abs1", "2026-11-29", "2026-11-30")
			if err == nil || books != nil || invalid != 0 || requests.Load() != 1 {
				t.Fatalf("books=%+v invalid=%d requests=%d err=%v", books, invalid, requests.Load(), err)
			}
		})
	}
}

func setupLeaderboardBookDays(t *testing.T) {
	t.Helper()
	setupRetreatBackfillDB(t)
	contributionMust(t, storage.DB.AutoMigrate(&model.LeaderboardBookDay{}, &model.LeaderboardBookDayEntry{}))
}

func saveTestLeaderboardBookDay(t *testing.T, day, account string, books map[string]*BookStat, invalid int) {
	t.Helper()
	contributionMust(t, replaceLeaderboardBookDay(storage.DB, model.LeaderboardBookDay{
		DayKey: day, AbsUserID: account, AttemptedAt: time.Now().UTC(), InvalidSessions: invalid,
	}, books))
}

func TestLeaderboardBooksCollectorFillsOnlyMissingDaysAndPersistsRetryState(t *testing.T) {
	setupLeaderboardBookDays(t)
	now := time.Date(2026, time.November, 30, 16, 30, 0, 0, time.UTC)
	for day := 1; day <= 28; day++ {
		saveTestLeaderboardBookDay(t, fmt.Sprintf("2026-11-%02d", day), "abs1", nil, 0)
	}
	var requestMu sync.Mutex
	requests := map[string]int{}
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		start, end := query.Get("start"), query.Get("end")
		requestMu.Lock()
		requests[start]++
		attempt := requests[start]
		requestMu.Unlock()
		if r.URL.Path != "/api/users/abs1/listening-books" || len(query) != 2 ||
			!(start == "2026-11-29" && end == "2026-11-30" || start == "2026-11-30" && end == "2026-12-01") {
			t.Errorf("unexpected request: %s", r.URL)
		}
		if start == "2026-11-29" {
			if attempt == 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprint(w, `{"books":[{"title":"backfilled","listenCount":2,"totalTime":60}],"invalidSessions":1}`)
			return
		}
		fmt.Fprint(w, `{"books":[],"invalidSessions":0}`)
	})

	if err := collectLeaderboardBookDays(now); err == nil {
		t.Fatal("failed day was marked successful")
	}
	for _, test := range []struct {
		period  string
		missing int
	}{{"daily", 0}, {"weekly", 1}, {"monthly", 1}} {
		start, end := leaderboardBookDates(test.period, now)
		books, invalid, missing, err := loadLeaderboardBookTop(start, end)
		if err != nil || missing != test.missing || len(books) != 0 || invalid != 0 {
			t.Fatalf("%s empty/partial distinction failed: books=%v invalid=%d missing=%d err=%v", test.period, books, invalid, missing, err)
		}
	}
	contributionMust(t, collectLeaderboardBookDays(now.Add(time.Minute)))
	contributionMust(t, collectLeaderboardBookDays(now.Add(leaderboardBookRetryInterval)))
	contributionMust(t, collectLeaderboardBookDays(now.Add(2*leaderboardBookRetryInterval)))
	for _, period := range []string{"weekly", "monthly"} {
		start, end := leaderboardBookDates(period, now)
		books, invalid, missing, err := loadLeaderboardBookTop(start, end)
		if err != nil || missing != 0 || invalid != 1 || len(books) != 1 || books[0].Title != "backfilled" || books[0].ListenCount != 2 {
			t.Fatalf("%s did not load backfill: books=%v invalid=%d missing=%d err=%v", period, books, invalid, missing, err)
		}
	}
	requestMu.Lock()
	defer requestMu.Unlock()
	if len(requests) != 2 || requests["2026-11-29"] != 2 || requests["2026-11-30"] != 1 {
		t.Fatalf("cleanup/reload refetched completed dates or ignored backoff: %v", requests)
	}
}

func TestLeaderboardBooksAggregateAllTitlesThenLimitAndReplaceSnapshots(t *testing.T) {
	setupLeaderboardBookDays(t)
	for day := 24; day <= 30; day++ {
		books := map[string]*BookStat{"every day": {ListenCount: 2, TotalTime: 60}}
		for rank := 1; rank <= 5; rank++ {
			books[fmt.Sprintf("single day %d/%d", day, rank)] = &BookStat{ListenCount: 3, TotalTime: float64(rank)}
		}
		saveTestLeaderboardBookDay(t, fmt.Sprintf("2026-11-%02d", day), "abs1", books, 1)
	}
	saveTestLeaderboardBookDay(t, "2026-11-23", "abs1", map[string]*BookStat{"outside": {ListenCount: 99, TotalTime: 1}}, 100)
	saveTestLeaderboardBookDay(t, "2026-11-30", "unbound", map[string]*BookStat{"unbound": {ListenCount: 99, TotalTime: 1}}, 100)
	bookTop, invalid, missing, err := loadLeaderboardBookTop("2026-11-30", "2026-12-01")
	if err != nil || missing != 0 || invalid != 1 || len(bookTop) != 5 || bookTop[0].Title != "single day 30/5" {
		t.Fatalf("unexpected daily books=%v invalid=%d missing=%d error=%v", bookTop, invalid, missing, err)
	}
	bookTop, invalid, missing, err = loadLeaderboardBookTop("2026-11-24", "2026-12-01")
	if err != nil || missing != 0 || invalid != 7 || len(bookTop) != 5 || bookTop[0].Title != "every day" || bookTop[0].ListenCount != 14 || bookTop[0].TotalTime != 420 {
		t.Fatalf("unexpected weekly books=%v invalid=%d missing=%d error=%v", bookTop, invalid, missing, err)
	}

	contributionMust(t, storage.DB.Exec(`CREATE TRIGGER reject_leaderboard_entry BEFORE INSERT ON leaderboard_book_day_entries WHEN NEW.title = 'reject' BEGIN SELECT RAISE(ABORT, 'injected failure'); END`).Error)
	if err := replaceLeaderboardBookDay(storage.DB, model.LeaderboardBookDay{DayKey: "2026-11-30", AbsUserID: "abs1", AttemptedAt: time.Now()}, map[string]*BookStat{"reject": {ListenCount: 1, TotalTime: 1}}); err == nil {
		t.Fatal("failed replacement was accepted")
	}
	bookTop, invalid, missing, err = loadLeaderboardBookTop("2026-11-30", "2026-12-01")
	if err != nil || missing != 0 || invalid != 1 || len(bookTop) != 5 {
		t.Fatalf("failed replacement erased snapshot: books=%v invalid=%d missing=%d error=%v", bookTop, invalid, missing, err)
	}
	saveTestLeaderboardBookDay(t, "2026-11-30", "abs1", map[string]*BookStat{"replacement": {ListenCount: 1, TotalTime: 15}}, 2)
	bookTop, invalid, missing, err = loadLeaderboardBookTop("2026-11-30", "2026-12-01")
	if err != nil || missing != 0 || invalid != 2 || len(bookTop) != 1 || bookTop[0].Title != "replacement" {
		t.Fatalf("replacement duplicated old counts: books=%v invalid=%d missing=%d error=%v", bookTop, invalid, missing, err)
	}
	contributionMust(t, storage.DB.Model(&model.User{}).Where("telegram_id = ?", 1).Update("abs_user_id", "unbound").Error)
	bookTop, invalid, missing, err = loadLeaderboardBookTop("2026-11-30", "2026-12-01")
	if err != nil || missing != 0 || invalid != 100 || len(bookTop) != 1 || bookTop[0].Title != "unbound" {
		t.Fatalf("rebind used stale account: books=%v invalid=%d missing=%d error=%v", bookTop, invalid, missing, err)
	}
}

func TestLeaderboardYesterdayDelayRefreshAndManualReplacement(t *testing.T) {
	setupLeaderboardBookDays(t)
	midnight := time.Date(2026, time.December, 1, 0, 0, 0, 0, storage.DailyOperationsLocation)
	for day := 1; day < 30; day++ {
		saveTestLeaderboardBookDay(t, fmt.Sprintf("2026-11-%02d", day), "abs1", nil, 0)
	}
	var calls atomic.Int32
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		attempt := calls.Add(1)
		if r.URL.Query().Get("start") != "2026-11-30" {
			t.Errorf("unexpected day: %s", r.URL)
		}
		if attempt == 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"books":[{"title":"book","listenCount":%d,"totalTime":60}],"invalidSessions":0}`, attempt)
	})
	read := func(count, gaps int) {
		t.Helper()
		books, _, missing, err := loadLeaderboardBookTop("2026-11-30", "2026-12-01")
		contributionMust(t, err)
		if missing != gaps || (count > 0 && (len(books) != 1 || books[0].ListenCount != count)) {
			t.Fatalf("count=%d missing=%d books=%v", count, missing, books)
		}
	}
	contributionMust(t, collectLeaderboardBookDays(midnight.Add(29*time.Minute)))
	read(0, 1)
	contributionMust(t, collectLeaderboardBookDays(midnight.Add(30*time.Minute)))
	read(1, 0)
	if err := collectLeaderboardBookDays(midnight.Add(7 * time.Hour)); err == nil {
		t.Fatal("expected refresh to fail")
	}
	read(1, 0)
	contributionMust(t, collectLeaderboardBookDays(midnight.Add(7*time.Hour+10*time.Minute)))
	if calls.Load() != 2 {
		t.Fatalf("unexpected automatic recollection count: %d", calls.Load())
	}
	contributionMust(t, RecollectLeaderboardBookDay(storage.DB, abs.DefaultClient, "2026-11-30", midnight.Add(9*time.Hour)))
	read(3, 0)
}
