package game

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func TestListeningCacheRequiresCurrentBindingAndValidFetchTime(t *testing.T) {
	setupRetreatBackfillDB(t)
	now := time.Now()
	stat := model.DailyListeningStat{UserID: 1, AbsUserID: "abs1", DayKey: SectDayKey(now), LastFetchedAt: now, RawSeconds: 3600}
	if err := storage.DB.Create(&stat).Error; err != nil {
		t.Fatal(err)
	}
	if _, ok := cachedDailyListeningDaysWithinTTL(1, "abs1", now); !ok {
		t.Fatal("current cache was rejected")
	}
	if _, ok := cachedDailyListeningDaysWithinTTL(1, "replacement", now); ok {
		t.Fatal("cache from another ABS identity was reused")
	}
	if _, ok := cachedDailyListeningDaysWithinTTL(1, "abs1", now.Add(-time.Minute)); ok {
		t.Fatal("future cache timestamp bypassed refresh")
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = 1").Update("abs_user_id", "replacement").Error; err != nil {
		t.Fatal(err)
	}
	if _, ok := cachedDailyListeningDaysWithinTTL(1, "abs1", now); ok {
		t.Fatal("obsolete binding reused its old cache")
	}
}

func TestListeningRefreshRejectsBindingChangedDuringABSRequest(t *testing.T) {
	setupRetreatBackfillDB(t)
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/listening-days") {
			t.Errorf("unexpected ABS path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := storage.DB.Model(&model.User{}).Where("telegram_id = 1").Update("abs_user_id", "replacement").Error; err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"days": map[string]float64{r.URL.Query().Get("day"): 1800}})
	})
	if _, ok := refreshDailyListeningStatsFromABS(1, "abs1", true); ok {
		t.Fatal("refresh accepted an obsolete binding")
	}
	var count int64
	if err := storage.DB.Model(&model.DailyListeningStat{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("obsolete response wrote daily stats: count=%d err=%v", count, err)
	}
}
