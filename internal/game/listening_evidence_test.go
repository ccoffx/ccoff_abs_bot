package game

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func TestSecretRealmUsesHistoricalRetreatTotalAndFailsClosed(t *testing.T) {
	setupListeningAbuseScheduleDB(t)
	if err := storage.DB.AutoMigrate(&model.Cultivation{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.User{TelegramID: 1, AbsUserID: "abs1", Role: "user", Status: "active"}).Error; err != nil {
		t.Fatal(err)
	}
	start, _ := sectDayRange(time.Now().AddDate(0, 0, -1))
	day := SectDayKey(start)
	retreat := model.SectCaveRetreat{UserID: 1, StartAt: start.Add(4 * time.Hour), EndAt: start.Add(8 * time.Hour), BaseRawSeconds: 4 * 3600, Status: "expired"}
	retreat.ListeningEvidenceJSON = retreatTestEvidence(retreat.StartAt, retreat.EndAt, 4*3600)
	if err := storage.DB.Create(&retreat).Error; err != nil {
		t.Fatal(err)
	}
	_, err := recordOfficialDailyListeningStats(1, "abs1", map[string]float64{day: 8 * 3600}, time.Now())
	contributionMust(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/listening-days") {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"days": map[string]float64{r.URL.Query().Get("day"): 0}})
			return
		}
		fmt.Fprint(w, `{"sessions":[]}`)
	}))
	defer server.Close()
	abs.DefaultClient = &abs.AbsClient{BaseURL: server.URL, Token: "test", HttpClient: server.Client()}
	snapshot, err := fetchSectSecretRealmListeningSnapshotFromABS("abs1")
	if err != nil || math.Abs(snapshot.EffectiveHours-7.2) > 1e-9 {
		t.Fatalf("ABS snapshot lost history: %+v %v", snapshot, err)
	}
	local, ok := freshSectSecretRealmSnapshotFromLocalDailyStats("abs1")
	if !ok || math.Abs(local.EffectiveHours-7.2) > 1e-9 {
		t.Fatalf("local snapshot lost history: %+v %t", local, ok)
	}
	updateCultivationAudioHours(1, snapshot.EffectiveHours)
	var cultivation model.Cultivation
	if err := storage.DB.Where("user_id = ?", 1).First(&cultivation).Error; err != nil || math.Abs(cultivation.TotalAudioTime-7.2) > 1e-9 {
		t.Fatalf("realm sync reduced cultivation: %+v %v", cultivation, err)
	}
	if err := storage.DB.Model(&retreat).UpdateColumn("listening_evidence_json", "invalid").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := fetchSectSecretRealmListeningSnapshotFromABS("abs1"); err == nil {
		t.Fatal("broken evidence silently returned a smaller cumulative value")
	}
	if _, ok := freshSectSecretRealmSnapshotFromLocalDailyStats("abs1"); ok {
		t.Fatal("local fallback discarded broken historical evidence")
	}
}
