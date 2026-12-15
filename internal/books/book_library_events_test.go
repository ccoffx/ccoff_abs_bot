package books

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
)

func TestLibraryEventCollection(t *testing.T) {
	for _, mode := range []string{"pages", "empty", "future", "invalid", "offline", "denied", "page_offline", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			db := setupBookAnnouncementStateDB(t)
			if err := db.AutoMigrate(&model.BookLibraryEvent{}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().Truncate(time.Second)
			for id, ts := range map[string]time.Time{"recent": now.Add(-time.Hour), "expired": now.Add(-73 * time.Hour), "future": now.Add(24 * time.Hour)} {
				if err := db.Create(&model.BookLibraryEvent{ItemID: id, RecentAt: ts, FirstSeenAt: ts, Title: id, LibraryID: "a", LibraryName: "A"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "offline" {
					w.WriteHeader(503)
					return
				}
				if r.URL.Path == "/api/libraries" {
					if mode == "mixed" {
						fmt.Fprint(w, `{"libraries":[{"id":"broken"},{"id":"a","name":"A"}]}`)
					} else if mode == "empty" {
						fmt.Fprint(w, `{"libraries":[]}`)
					} else {
						fmt.Fprint(w, `{"libraries":[{"id":"a","name":"A"}]}`)
					}
					return
				}
				if mode == "denied" || r.URL.Path == "/api/libraries/broken/items" {
					w.WriteHeader(403)
					return
				}
				if mode == "page_offline" {
					w.WriteHeader(503)
					return
				}
				if mode == "invalid" {
					fmt.Fprint(w, `{"error":"unavailable"}`)
					return
				}
				q := r.URL.Query()
				limit, _ := strconv.Atoi(q.Get("limit"))
				page, _ := strconv.Atoi(q.Get("page"))
				items := []map[string]any{}
				if mode == "pages" || mode == "mixed" {
					for i := page * limit; i < 23 && i < (page+1)*limit; i++ {
						items = append(items, map[string]any{"id": strconv.Itoa(i), "libraryId": "a", "addedAt": now.Add(-time.Duration(i) * time.Second).UnixMilli()})
					}
				}
				if mode == "future" {
					items = append(items, map[string]any{"id": "clock_error", "libraryId": "a", "addedAt": now.Add(time.Hour).UnixMilli()})
				}
				json.NewEncoder(w).Encode(map[string]any{"results": items})
			}))
			defer srv.Close()
			old := abs.DefaultClient
			abs.DefaultClient = &abs.AbsClient{BaseURL: srv.URL, Token: "test", HttpClient: srv.Client()}
			defer func() { abs.DefaultClient = old }()
			switch mode {
			case "offline", "future", "page_offline":
				got, err := GetRecentBookAnnouncementCandidates(abs.DefaultClient, 0, now)
				if err != nil || len(got) != 1 || got[0].ItemID != "recent" {
					t.Fatalf("unexpected fallback: %+v %v", got, err)
				}
			case "mixed":
				if err := scanAndPersistBookLibraryEvents(now); err == nil {
					t.Fatal("lost library error")
				}
				var n int64
				if err := db.Model(&model.BookLibraryEvent{}).Where("item_id='22'").Count(&n).Error; err != nil || n != 1 {
					t.Fatal("healthy library lost", err)
				}
				fallthrough
			case "denied", "invalid":
				if got, err := GetRecentBookAnnouncementCandidates(abs.DefaultClient, 0, now); err == nil || len(got) > 0 {
					t.Fatal("cache masked invalid response")
				}

			default:
				if err := scanAndPersistBookLibraryEvents(now); err != nil {
					t.Fatal(err)
				}
				var count int64
				if err := db.Model(&model.BookLibraryEvent{}).Where("item_id='expired'").Count(&count).Error; err != nil || count != 0 {
					t.Fatal("expired event retained", err)
				}
				if mode == "pages" {
					if err := db.Model(&model.BookLibraryEvent{}).Where("recent_at BETWEEN ? AND ?", now.Add(-time.Minute), now).Count(&count).Error; err != nil || count != 23 {
						t.Fatal("missing batch additions", count, err)
					}
				}
			}
		})
	}
}

func TestPartialScanPreservesAllLiveCandidates(t *testing.T) {
	for _, mode := range []string{"cache", "no_table"} {
		t.Run(mode, func(t *testing.T) {
			db := setupBookAnnouncementStateDB(t)
			if mode == "cache" {
				if err := db.AutoMigrate(&model.BookLibraryEvent{}); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().Truncate(time.Second)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/libraries":
					fmt.Fprint(w, `{"libraries":[{"id":"a","name":"A"},{"id":"b","name":"B"}]}`)
				case "/api/libraries/a/items":
					items := []map[string]any{}
					for i := 0; i < 13; i++ {
						items = append(items, map[string]any{"id": strconv.Itoa(i), "libraryId": "a", "addedAt": now.Add(-time.Duration(i) * time.Second).UnixMilli()})
					}
					json.NewEncoder(w).Encode(map[string]any{"results": items})
				default:
					w.WriteHeader(503)
				}
			}))
			defer srv.Close()
			client := &abs.AbsClient{BaseURL: srv.URL, Token: "test", HttpClient: srv.Client()}
			got, err := GetRecentBookAnnouncementCandidates(client, 0, now)
			if err != nil || len(got) != 13 || got[12].ItemID != "12" {
				t.Fatalf("live results lost: %d %v", len(got), err)
			}
		})
	}
}

func TestOlderScanCannotOverwriteNewerMetadata(t *testing.T) {
	db := setupBookAnnouncementStateDB(t)
	if err := db.AutoMigrate(&model.BookLibraryEvent{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	item := BookAnnouncementCandidate{ItemID: "1", LibraryID: "a", LibraryName: "A", RecentAt: now.Add(-time.Hour)}
	for _, offset := range []int{0, 2, 1} {
		item.Title = strconv.Itoa(offset)
		if err := persistLibraryEvents([]BookAnnouncementCandidate{item}, now.Add(time.Duration(offset)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := loadRecentBookLibraryEvents(10, now)
	if err != nil || len(got) != 1 || got[0].Title != "2" || !got[0].FirstSeenAt.Equal(now) {
		t.Fatal("stale scan overwrote cache", got, err)
	}
}

func TestLibraryCacheUsesAbsoluteEventTime(t *testing.T) {
	db := setupBookAnnouncementStateDB(t)
	if err := db.AutoMigrate(&model.BookLibraryEvent{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	items := []BookAnnouncementCandidate{
		{ItemID: "recent", RecentAt: now.Add(-time.Minute).UTC()},
		{ItemID: "older", RecentAt: now.Add(-time.Hour)},
		{ItemID: "future", RecentAt: now.Add(time.Hour).UTC()},
		{ItemID: "near_cutoff", RecentAt: now.Add(-bookLibraryEventLookback + time.Minute).UTC()},
	}
	if err := persistLibraryEvents(items, now); err != nil {
		t.Fatal(err)
	}
	got, err := loadRecentBookLibraryEvents(10, now)
	if err != nil || len(got) != 3 || got[0].ItemID != "recent" || got[1].ItemID != "older" || got[2].ItemID != "near_cutoff" {
		t.Fatal("timezone-dependent cache", got, err)
	}
}

func TestPartialScanDoesNotReturnSupersededMetadata(t *testing.T) {
	db := setupBookAnnouncementStateDB(t)
	if err := db.AutoMigrate(&model.BookLibraryEvent{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	old := BookAnnouncementCandidate{ItemID: "one", LibraryID: "a", LibraryName: "A", Title: "old", RecentAt: now.Add(-time.Minute)}
	newer := old
	newer.Title = "corrected"
	if err := persistLibraryEvents([]BookAnnouncementCandidate{newer}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := persistLibraryEvents([]BookAnnouncementCandidate{old}, now); err != nil {
		t.Fatal(err)
	}
	got, err := cachedBookCandidates(now, []BookAnnouncementCandidate{old}, fmt.Errorf("partial scan"))
	if err != nil || len(got) != 1 || got[0].Title != newer.Title {
		t.Fatal(got, err)
	}
}

func TestLibraryScanDoesNotStopAtFallbackDate(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items := []map[string]any{}
		if r.URL.Query().Get("page") == "0" {
			for i := range bookRequestAnnouncementQueryLimit {
				items = append(items, map[string]any{"id": strconv.Itoa(i), "createdAt": now.Add(-time.Hour).UnixMilli()})
			}
		} else {
			items = append(items, map[string]any{"id": "recent", "updatedAt": now.UnixMilli()})
		}
		json.NewEncoder(w).Encode(items)
	}))
	defer srv.Close()
	client := &abs.AbsClient{BaseURL: srv.URL, Token: "test", HttpClient: srv.Client()}
	got, err := scanRecentLibraryItems(client, []absLibrarySummary{{ID: "a"}}, 20*time.Minute, now)
	if err != nil || len(got) != 1 || got[0].ItemID != "recent" {
		t.Fatalf("missing recent item: %v %v", got, err)
	}
}

func TestLibraryTimeDecoding(t *testing.T) {
	for _, raw := range []string{"null", `""`, `"bad"`, "1000000000000", "946684800000"} {
		stamp := absFlexibleTime{Time: time.Now()}
		if err := json.Unmarshal([]byte(raw), &stamp); err != nil {
			t.Fatal(err)
		}
		var want time.Time
		if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
			want = time.UnixMilli(ms)
		}
		if !stamp.Equal(want) {
			t.Errorf("%s: got %v want %v", raw, stamp.Time, want)
		}
	}
}
