package game

import (
	"fmt"
	"math"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"gorm.io/gorm"
)

func saveRetreatDailySample(t *testing.T, absID string, seconds float64, requestedAt, receivedAt time.Time) {
	t.Helper()
	_, err := recordListeningDays(1, absID, map[string]float64{SectDayKey(requestedAt): seconds}, requestedAt, receivedAt, true)
	contributionMust(t, err)
}

func createSnapshotRetreat(t *testing.T, start, end time.Time) model.SectCaveRetreat {
	t.Helper()
	retreat := model.SectCaveRetreat{UserID: 1, StartAt: start, EndAt: end, Status: sectRetreatStatusActive, ListeningFinalNextAt: &end}
	contributionMust(t, storage.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		retreat.BaseRawSeconds, retreat.ListeningSnapshotJSON, err = startSectRetreatListeningInTx(tx, 1, "abs1", start.Add(-time.Second), start)
		if err != nil {
			return err
		}
		return createSectCaveRetreatInTx(tx, &retreat)
	}))
	return retreat
}

func savedRetreat(t *testing.T, id uint) model.SectCaveRetreat {
	t.Helper()
	var retreat model.SectCaveRetreat
	contributionMust(t, storage.DB.First(&retreat, id).Error)
	return retreat
}

func expectRetreatSnapshotSeconds(t *testing.T, id uint, day time.Time, want float64) {
	t.Helper()
	seconds, err := sectRetreatSnapshotSecondsForDay(savedRetreat(t, id), sectStartOfDay(day))
	contributionMust(t, err)
	if math.Abs(seconds-want) > 1e-9 {
		t.Fatalf("day %s seconds = %g, want %g", SectDayKey(day), seconds, want)
	}
}

func TestRetreatListeningUsesDailySamplesAndLocksAtDeadline(t *testing.T) {
	setupRetreatBackfillDB(t)
	start := sectStartOfDay(time.Now()).AddDate(0, 0, -1).Add(10 * time.Hour)
	end := start.Add(2 * time.Hour)
	beforeStart := start.Add(-time.Second)
	saveRetreatDailySample(t, "abs1", 14400, beforeStart, beforeStart)
	retreat := createSnapshotRetreat(t, start, end)

	// A request that started before the retreat updates the normal ledger only.
	earlyRequest := start.Add(-time.Millisecond)
	saveRetreatDailySample(t, "abs1", 14400, earlyRequest, start.Add(time.Second))
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 0)
	within := start.Add(time.Hour)
	saveRetreatDailySample(t, "abs1", 21600, within, within)
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 3600)
	if got := officialTotal(t); math.Abs(got-5.4) > 1e-9 {
		t.Fatalf("ordinary settlement did not include the snapshot bonus: %g", got)
	}
	frozen := savedRetreat(t, retreat.ID).ListeningSnapshotJSON
	saveRetreatDailySample(t, "abs1", 25200, end.Add(-time.Second), end)
	saveRetreatDailySample(t, "abs1", 28800, end.Add(time.Minute), end.Add(time.Minute))
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 3600)
	if savedRetreat(t, retreat.ID).ListeningSnapshotJSON != frozen {
		t.Fatal("a sample reaching the deadline or later replaced the frozen snapshot")
	}
	stat := officialStat(t, SectDayKey(start))
	if math.Abs(stat.AppliedBaseHours-stat.AppliedEffectiveHours-0.2) > 1e-9 {
		t.Fatalf("the frozen bonus changed on a later daily refresh: %+v", stat)
	}
}

func TestRetreatListeningFreezesEachBeijingDayAndIgnoresRebinding(t *testing.T) {
	setupRetreatBackfillDB(t)
	midnight := sectStartOfDay(time.Now()).AddDate(0, 0, -1)
	start := midnight.Add(-time.Hour)
	beforeStart := start.Add(-time.Second)
	saveRetreatDailySample(t, "abs1", 14400, beforeStart, beforeStart)
	retreat := createSnapshotRetreat(t, start, midnight.Add(time.Hour))

	beforeMidnight := midnight.Add(-30 * time.Minute)
	saveRetreatDailySample(t, "abs1", 21600, beforeMidnight, beforeMidnight)
	afterMidnight := midnight.Add(20 * time.Minute)
	saveRetreatDailySample(t, "abs1", 3600, afterMidnight, afterMidnight)
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 1800)
	expectRetreatSnapshotSeconds(t, retreat.ID, midnight, 1200)
	frozen := savedRetreat(t, retreat.ID).ListeningSnapshotJSON

	contributionMust(t, storage.DB.Model(&model.User{}).Where("telegram_id = ?", 1).Update("abs_user_id", "abs2").Error)
	afterMidnight = afterMidnight.Add(time.Minute)
	saveRetreatDailySample(t, "abs2", 3600, afterMidnight, afterMidnight)
	if savedRetreat(t, retreat.ID).ListeningSnapshotJSON != frozen {
		t.Fatal("new binding replaced the original account's snapshot")
	}
}

func TestActiveLegacyRetreatKeepsEvidenceAndCountsOnlyNewSnapshotGrowth(t *testing.T) {
	setupRetreatBackfillDB(t)
	start := sectStartOfDay(time.Now()).AddDate(0, 0, -1).Add(10 * time.Hour)
	retreat := model.SectCaveRetreat{
		UserID: 1, StartAt: start, EndAt: start.Add(4 * time.Hour), Status: sectRetreatStatusActive,
		BaseRawSeconds: 14400, ListeningScanAbsUserID: "abs1",
		ListeningEvidenceJSON: retreatTestEvidence(start, start.Add(time.Hour), 3600),
	}
	contributionMust(t, storage.DB.Create(&retreat).Error)
	first := start.Add(90 * time.Minute)
	saveRetreatDailySample(t, "abs1", 19800, first, first)
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 0)
	if savedRetreat(t, retreat.ID).ListeningEvidenceJSON != retreat.ListeningEvidenceJSON {
		t.Fatal("first snapshot replaced the existing evidence")
	}
	second := first.Add(30 * time.Minute)
	saveRetreatDailySample(t, "abs1", 21600, second, second)
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 1800)
	stat := officialStat(t, SectDayKey(start))
	if math.Abs(stat.AppliedBaseHours-stat.AppliedEffectiveHours-0.3) > 1e-9 {
		t.Fatalf("legacy and new progress were not combined correctly: %+v", stat)
	}
}

func TestRetreatListeningRollsBackWithDailySettlement(t *testing.T) {
	setupRetreatBackfillDB(t)
	start := sectStartOfDay(time.Now()).AddDate(0, 0, -1).Add(10 * time.Hour)
	beforeStart := start.Add(-time.Second)
	saveRetreatDailySample(t, "abs1", 14400, beforeStart, beforeStart)
	retreat := createSnapshotRetreat(t, start, start.Add(2*time.Hour))
	contributionMust(t, storage.DB.Exec(`CREATE TRIGGER reject_retreat_daily_settlement
		BEFORE UPDATE OF applied_base_hours ON daily_listening_stats
		BEGIN SELECT RAISE(ABORT, 'injected settlement failure'); END`).Error)
	sample := start.Add(time.Hour)
	_, err := recordListeningDays(1, "abs1", map[string]float64{SectDayKey(sample): 18000}, sample, sample, true)
	if err == nil {
		t.Fatal("settlement failure was accepted")
	}
	if savedRetreat(t, retreat.ID).ListeningSnapshotJSON != retreat.ListeningSnapshotJSON ||
		officialStat(t, SectDayKey(start)).CappedSeconds != 14400 {
		t.Fatal("failed settlement published the retreat or daily snapshot")
	}
	contributionMust(t, storage.DB.Exec("DROP TRIGGER reject_retreat_daily_settlement").Error)
	saveRetreatDailySample(t, "abs1", 18000, sample, sample)
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 3600)
}

func TestRetreatFinalListeningRetriesAndLocksUsingDailyEndpoint(t *testing.T) {
	setupRetreatBackfillDB(t)
	now := time.Now()
	cutoff := now.Add(-time.Second)
	start := cutoff.Add(-time.Minute)
	if !sectStartOfDay(now).Before(start.Add(-time.Second)) {
		t.Skip("the daily final sampling window closes at Beijing midnight")
	}
	beforeStart := start.Add(-time.Second)
	saveRetreatDailySample(t, "abs1", 0, beforeStart, beforeStart)
	retreat := createSnapshotRetreat(t, start, cutoff)
	var requests atomic.Int64
	day := SectDayKey(now)
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/users/abs1/listening-days" || r.URL.Query().Get("day") != day {
			t.Errorf("unexpected final request: %s", r.URL)
		}
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"days":{%q:120}}`, day)
	})
	contributionMust(t, RunSectRetreatFinalListening(now))
	pending := savedRetreat(t, retreat.ID)
	if pending.ListeningFinalNextAt == nil || requests.Load() != 1 {
		t.Fatal("failed final sample was not scheduled for retry")
	}
	contributionMust(t, RunSectRetreatFinalListening(now))
	if requests.Load() != 1 {
		t.Fatal("retry was attempted before the scheduled time")
	}
	contributionMust(t, RunSectRetreatFinalListening(pending.ListeningFinalNextAt.Add(time.Second)))
	frozen := savedRetreat(t, retreat.ID)
	final, err := decodeSectRetreatListeningSnapshot(frozen)
	contributionMust(t, err)
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 60)
	if !final.Finalized || frozen.ListeningFinalNextAt != nil || final.FinalAttempts != 2 || requests.Load() != 2 {
		t.Fatalf("final result was not locked: %+v requests=%d", final, requests.Load())
	}
	contributionMust(t, RunSectRetreatFinalListening(cutoff.Add(activityFinalSnapshotGrace)))
	if requests.Load() != 2 {
		t.Fatal("finalized retreat requested another sample")
	}
}

func TestRetreatFinalListeningAfterWindowKeepsSavedProgress(t *testing.T) {
	setupRetreatBackfillDB(t)
	start := sectStartOfDay(time.Now()).AddDate(0, 0, -1).Add(10 * time.Hour)
	cutoff := start.Add(2 * time.Hour)
	beforeStart := start.Add(-time.Second)
	saveRetreatDailySample(t, "abs1", 0, beforeStart, beforeStart)
	retreat := createSnapshotRetreat(t, start, cutoff)
	sampled := start.Add(time.Hour)
	saveRetreatDailySample(t, "abs1", 300, sampled, sampled)
	var requests atomic.Int64
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	contributionMust(t, RunSectRetreatFinalListening(cutoff.Add(activityFinalSnapshotGrace)))
	saved := savedRetreat(t, retreat.ID)
	final, err := decodeSectRetreatListeningSnapshot(saved)
	contributionMust(t, err)
	expectRetreatSnapshotSeconds(t, retreat.ID, start, 300)
	if !final.Finalized || saved.ListeningFinalNextAt != nil || requests.Load() != 0 {
		t.Fatalf("expired sampling window did not keep the saved result: %+v", final)
	}
}

func TestRetreatFinalAcrossMidnightPaysBeforeOrdinaryObservation(t *testing.T) {
	setupRetreatBackfillDB(t)
	now := time.Now()
	midnight := sectStartOfDay(now)
	if now.Sub(midnight) <= 5*time.Hour {
		t.Skip("the test needs five elapsed hours on the final sample day")
	}
	start, cutoff := midnight.Add(-time.Minute), now.Add(-time.Second)
	before := start.Add(-time.Second)
	saveRetreatDailySample(t, "abs1", 0, before, before)
	retreat := createSnapshotRetreat(t, start, cutoff)
	day := SectDayKey(now)
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"days":{%q:18000}}`, day)
	})
	contributionMust(t, RunSectRetreatFinalListening(now))
	expectRetreatSnapshotSeconds(t, retreat.ID, now, 18000)
	row := officialStat(t, day)
	if row.Source != model.ListeningSourceRetreatBonus || !row.LastFetchedAt.IsZero() || row.EffectiveHours != 0 || math.Abs(officialTotal(t)-.2) > 1e-9 {
		t.Fatalf("closed snapshot not settled as bonus only: row=%+v total=%v", row, officialTotal(t))
	}
	contributionMust(t, RunSectRetreatFinalListening(time.Now()))
	contributionMust(t, func() error {
		at := time.Now()
		_, err := recordCurrentListeningDay(1, "abs1", 18000, at)
		return err
	}())
	observed := officialStat(t, day)
	if observed.ID != row.ID || observed.Source != "abs_days" || observed.LastFetchedAt.IsZero() ||
		math.Abs(officialTotal(t)-4.8) > 1e-9 {
		t.Fatalf("ordinary sample did not replace the same row and preserve its one bonus: row=%+v total=%v", observed, officialTotal(t))
	}
}
