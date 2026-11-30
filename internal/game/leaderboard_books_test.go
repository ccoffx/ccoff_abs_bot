package game

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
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
			books, invalid, err := fetchLeaderboardBookStats("abs1", start, end)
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
	books, invalid, err := fetchLeaderboardBookStats("abs1", "2026-11-29", "2026-11-30")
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
			books, invalid, err := fetchLeaderboardBookStats("abs1", "2026-11-29", "2026-11-30")
			if err == nil || books != nil || invalid != 0 || requests.Load() != 1 {
				t.Fatalf("books=%+v invalid=%d requests=%d err=%v", books, invalid, requests.Load(), err)
			}
		})
	}
}
