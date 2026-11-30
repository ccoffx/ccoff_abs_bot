package game

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func TestManualListeningRefreshBypassesFreshCache(t *testing.T) {
	setupRetreatBackfillDB(t)
	if err := storage.DB.AutoMigrate(&model.Cultivation{}, &model.CultivationUpgradeEvent{}, &model.SectMember{}, &model.Sect{}, &model.RankTitleHolder{}, &model.RankTitleHistory{}, &model.TitleEquipment{}, &model.WorldBossEvent{}, &model.WorldBossParticipant{}, &model.GardenPlanting{}, &model.GardenAlchemyRecord{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Exec("CREATE UNIQUE INDEX ux_refresh_cultivation ON cultivations(user_id)").Error; err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	today := SectDayKey(time.Now())
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/listening-days") {
			seconds := requests.Add(1) * 60
			fmt.Fprintf(w, `{"days":{%q:%d}}`, today, seconds)
			return
		}
		fmt.Fprint(w, `{"sessions":[]}`)
	})
	if _, ok := refreshDailyListeningStatsFromABS(1, "abs1", true); !ok {
		t.Fatal("initial refresh failed")
	}
	if days, ok := RefreshDailyListeningStatsFromABS(1, "abs1"); !ok || days[today] != 60 || requests.Load() != 1 {
		t.Fatalf("automatic view did not reuse cache: days=%v calls=%d", days, requests.Load())
	}
	stat, _, ok, err := refreshUserDailyListeningAndCultivation(1)
	if err != nil || !ok || stat.RawSeconds != 120 || requests.Load() != 2 {
		t.Fatalf("manual self refresh used cache: stat=%+v calls=%d err=%v", stat, requests.Load(), err)
	}
	success, total, skipped, err := RefreshAllDailyListeningStatsWithOptions(true)
	if err != nil || success != 1 || total != 1 || skipped != 0 || requests.Load() != 3 {
		t.Fatalf("forced all refresh: success=%d total=%d skipped=%d calls=%d err=%v", success, total, skipped, requests.Load(), err)
	}
	if err := storage.DB.Create(&model.SectMember{SectID: 1, UserID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if n := refreshSectMembersDailyListeningStats(1, 20); n != 1 || requests.Load() != 4 {
		t.Fatalf("forced sect refresh: success=%d calls=%d", n, requests.Load())
	}
}

func TestOlderDailySnapshotCannotUndoNewerAcrossTimezones(t *testing.T) {
	setupRetreatBackfillDB(t)
	newer := time.Date(2026, 11, 6, 4, 0, 0, 0, time.UTC)
	older := newer.Add(-time.Hour).In(leaderboardLocation)
	day := SectDayKey(older)
	if _, err := recordOfficialDailyListeningStatsAt(1, "abs1", map[string]float64{day: 7200}, newer, newer.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := recordOfficialDailyListeningStatsAt(1, "abs1", map[string]float64{day: 3600}, older, newer.Add(time.Minute)); err == nil {
		t.Fatal("stale daily snapshot accepted")
	}
	var stat model.DailyListeningStat
	if err := storage.DB.Where("user_id = ? AND day_key = ?", 1, day).First(&stat).Error; err != nil || stat.RawSeconds != 7200 || !stat.LastFetchedAt.Equal(newer) {
		t.Fatalf("newer snapshot overwritten: %+v err=%v", stat, err)
	}
	// A newer decrease is recorded without deducting recognized time.
	if _, err := recordOfficialDailyListeningStatsAt(1, "abs1", map[string]float64{day: 1800}, newer.Add(time.Second), newer.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.First(&stat, stat.ID).Error; err != nil || stat.OfficialRawSeconds != 1800 || stat.CappedSeconds != 7200 {
		t.Fatalf("legitimate downward correction blocked: %+v err=%v", stat, err)
	}
}

func TestListeningRequestCrossingMidnightKeepsNewDay(t *testing.T) {
	start, _ := time.Parse(time.RFC3339, "2026-11-05T23:59:59+08:00")
	end := start.Add(2 * time.Second)
	records := buildOfficialDailyListeningRecords(1, "abs1", map[string]float64{"2026-11-05": 7200, "2026-11-06": 1}, start, end)
	if len(records) != 2 {
		t.Fatalf("midnight request dropped day: %+v", records)
	}
	for _, record := range records {
		if !record.LastFetchedAt.Equal(start) || (record.DayKey == "2026-11-06" && record.RawSeconds != 1) {
			t.Fatalf("midnight request lost ordering or seconds: %+v", record)
		}
	}
}
