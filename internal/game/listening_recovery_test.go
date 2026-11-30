package game

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func recoveryListeningDay(t *testing.T, day string) model.DailyListeningStat {
	t.Helper()
	var stat model.DailyListeningStat
	if err := storage.DB.Where("user_id = ? AND day_key = ?", 1, day).First(&stat).Error; err != nil {
		t.Fatal(err)
	}
	return stat
}

func TestPersonalReportWithoutCacheWaitsForBackgroundSynchronization(t *testing.T) {
	setupRetreatBackfillDB(t)
	source := SectDayKey(time.Now().In(leaderboardLocation).AddDate(0, 0, -1))
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/listening-days"):
			_ = json.NewEncoder(w).Encode(map[string]any{"totalTime": 7200, "days": map[string]float64{source: 7200}})
		case strings.HasSuffix(r.URL.Path, "/listening-sessions"):
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			fmt.Fprint(w, `{"mediaProgress":[]}`)
		}
	})
	report := GetPersonalReport(abs.DefaultClient, "abs1")
	for _, want := range []string{"今日实际听书: 待同步", "今日净修为: 待同步"} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %q: %s", want, report)
		}
	}
}
