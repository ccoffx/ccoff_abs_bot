package game

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func waitSectRetreatPreparations(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sectRetreatPreparations.WaitIdle(ctx); err != nil {
		t.Fatal("retreat preparation did not finish", err)
	}
}

func setupRetreatPreparation(t *testing.T, personal bool) (*tgbotapi.BotAPI, *tgbotapi.Message, func()) {
	t.Helper()
	bot := setupSectRegressionTest(t)
	now := time.Now()
	contributionMust(t, storage.DB.Model(&model.Sect{}).Where("id = 1").Updates(map[string]any{"level": 4, "prestige": 1000}).Error)
	contributionMust(t, storage.DB.Model(&model.SectMember{}).Where("user_id = 1").Updates(map[string]any{"role": SectRoleOwner, "cave_unlocked_at": now, "personal_prestige": 100}).Error)
	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 1, FirstName: "道友"}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}}
	return bot, msg, func() {
		if personal {
			handleStartPersonalSectCaveRetreat(bot, msg, true)
		} else {
			handleStartSectCaveRetreat(bot, msg, true)
		}
	}
}

func TestRetreatPreparationDoesNotWaitForFullBatchOrUseCachedBaseline(t *testing.T) {
	for _, personal := range []bool{true, false} {
		t.Run(fmt.Sprint("personal=", personal), func(t *testing.T) {
			_, _, submit := setupRetreatPreparation(t, personal)
			contributionMust(t, storage.DB.Create(&model.DailyListeningStat{UserID: 1, AbsUserID: "abs1", DayKey: SectDayKey(time.Now()), CappedSeconds: 14400, OfficialRawSeconds: 14400, LastFetchedAt: time.Now()}).Error)
			var requests atomic.Int32
			bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(503) })
			t.Cleanup(func() { waitSectRetreatPreparations(t) })
			listeningRefreshMu.Lock()
			submit()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			err := sectRetreatPreparations.WaitIdle(ctx)
			cancel()
			listeningRefreshMu.Unlock()
			if err != nil {
				t.Fatal("retreat waited behind the full batch", err)
			}
			var count int64
			contributionMust(t, storage.DB.Model(&model.SectCaveRetreat{}).Count(&count).Error)
			if requests.Load() != 0 || count != 0 {
				t.Fatalf("blocked preparation used a cached baseline or made a request: count=%d requests=%d", count, requests.Load())
			}
		})
	}
}

func TestRetreatPreparationRefreshesBaselineEvenWithFreshCache(t *testing.T) {
	for _, personal := range []bool{true, false} {
		t.Run(fmt.Sprint("personal=", personal), func(t *testing.T) {
			_, _, submit := setupRetreatPreparation(t, personal)
			now := time.Now()
			day := SectDayKey(now)
			seconds := min(60, now.Sub(sectStartOfDay(now)).Seconds()/2)
			contributionMust(t, storage.DB.Create(&model.DailyListeningStat{
				UserID: 1, AbsUserID: "abs1", DayKey: day, LastFetchedAt: now,
			}).Error)
			var requests atomic.Int32
			bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/api/users/abs1/listening-days" || r.URL.Query().Get("day") != day {
					t.Errorf("unexpected baseline request: %s", r.URL)
				}
				fmt.Fprintf(w, `{"days":{%q:%g}}`, day, seconds)
			})
			submit()
			waitSectRetreatPreparations(t)
			var retreat model.SectCaveRetreat
			contributionMust(t, storage.DB.First(&retreat, "user_id = 1").Error)
			snapshot, err := decodeSectRetreatListeningSnapshot(retreat)
			contributionMust(t, err)
			if requests.Load() != 1 || snapshot.AbsUserID != "abs1" || snapshot.BaselineSeconds != seconds ||
				retreat.ListeningFinalNextAt == nil || !retreat.ListeningFinalNextAt.Equal(retreat.EndAt) {
				t.Fatalf("fresh baseline not recorded: retreat=%+v requests=%d", retreat, requests.Load())
			}
		})
	}
}

func TestQueuedRetreatRechecksMembershipBeforePreparation(t *testing.T) {
	for _, personal := range []bool{true, false} {
		t.Run(fmt.Sprint("personal=", personal), func(t *testing.T) {
			_, _, submit := setupRetreatPreparation(t, personal)
			release := make(chan struct{})
			for _, key := range []string{"hold-a", "hold-b"} {
				sectRetreatPreparations.Submit(key, func() { <-release }, false)
			}
			var requests atomic.Int32
			bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(503) })
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(release) }); waitSectRetreatPreparations(t) })
			submit()
			contributionMust(t, storage.DB.Where("user_id = 1").Delete(&model.SectMember{}).Error)
			once.Do(func() { close(release) })
			waitSectRetreatPreparations(t)
			var count int64
			contributionMust(t, storage.DB.Model(&model.SectCaveRetreat{}).Count(&count).Error)
			var sect model.Sect
			contributionMust(t, storage.DB.First(&sect, 1).Error)
			if requests.Load() != 0 || count != 0 || sect.Prestige != 1000 {
				t.Fatal("queued retreat used obsolete membership")
			}
		})
	}
}

func TestRetreatWithoutUsableBaselineDoesNotCharge(t *testing.T) {
	for _, personal := range []bool{true, false} {
		t.Run(fmt.Sprint("personal=", personal), func(t *testing.T) {
			_, _, submit := setupRetreatPreparation(t, personal)
			var requests atomic.Int32
			bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(503) })
			t.Cleanup(func() { waitSectRetreatPreparations(t) })
			submit()
			waitSectRetreatPreparations(t)
			var count int64
			contributionMust(t, storage.DB.Model(&model.SectCaveRetreat{}).Count(&count).Error)
			var member model.SectMember
			var sect model.Sect
			contributionMust(t, storage.DB.First(&member, "user_id = 1").Error)
			contributionMust(t, storage.DB.First(&sect, 1).Error)
			if count != 0 || member.PersonalPrestige != 100 || sect.Prestige != 1000 || requests.Load() != 1 {
				t.Fatal("unknown baseline was treated as zero and charged")
			}
		})
	}
}
