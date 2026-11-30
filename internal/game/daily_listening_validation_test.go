package game

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/storage"
)

func TestDailyListeningValidationReportAndAtomicFailure(t *testing.T) {
	setupRetreatBackfillDB(t)
	now := time.Now().In(storage.DailyOperationsLocation)
	day := SectDayKey(now)
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/listening-days"):
			_ = json.NewEncoder(w).Encode(map[string]any{"totalTime": 86400, "days": map[string]float64{day: 24 * 3600}})
		default:
			fmt.Fprint(w, `{"mediaProgress":[]}`)
		}
	})
	if _, _, _, err := refreshUserDailyListeningAndCultivation(1); err != nil {
		t.Fatal(err)
	}
	report := GetPersonalReport(abs.DefaultClient, "abs1")
	stat := recoveryListeningDay(t, day)
	for _, want := range []string{"今日实际听书: 24.00 小时", fmt.Sprintf("今日有效计入听书: %.2f 小时", stat.CappedSeconds/3600), "超出实际时间范围的部分未计入"} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q: %s", want, report)
		}
	}
	detail := formatDailyListeningStat("test", stat, stat.EffectiveHours)
	if !strings.Contains(detail, "ABS 原始归属统计：`24.00` 小时") || !strings.Contains(detail, "有效计入听书") {
		t.Fatalf("detail does not distinguish raw and eligible: %s", detail)
	}
	cache, ok := cachedDailyListeningDaysWithinTTL(1, "abs1", time.Now())
	if !ok || cache[day] != stat.CappedSeconds {
		t.Fatalf("cache bypassed validation: %v %t", cache, ok)
	}
	if err := storage.DB.Exec("CREATE TRIGGER reject_daily_validation BEFORE UPDATE ON daily_listening_stats BEGIN SELECT RAISE(ABORT, 'injected failure'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, ok := refreshDailyListeningStatsFromABS(1, "abs1", true); ok {
		t.Fatal("injected daily write failure accepted")
	}
	after := recoveryListeningDay(t, day)
	if after.OfficialRawSeconds != stat.OfficialRawSeconds || after.RawSeconds != stat.RawSeconds || after.CappedSeconds != stat.CappedSeconds || after.ValidationJSON != stat.ValidationJSON || !after.LastFetchedAt.Equal(stat.LastFetchedAt) {
		t.Fatalf("failed transaction changed raw, credit or audit: before=%+v after=%+v", stat, after)
	}
	report = GetPersonalReport(abs.DefaultClient, "abs1")
	if !strings.Contains(report, "使用上次成功统计") || !strings.Contains(report, fmt.Sprintf("今日有效计入听书: %.2f 小时", stat.CappedSeconds/3600)) || !strings.Contains(report, "超出实际时间范围的部分未计入") {
		t.Fatalf("cached report lost validated credit: %s", report)
	}
}
