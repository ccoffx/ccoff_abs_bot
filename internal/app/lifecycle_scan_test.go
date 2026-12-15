package app

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/lifecycle"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func TestLifecycleSkipsHealthyUsersAndRetiresForbiddenNotice(t *testing.T) {
	now := time.Now()
	lifecycleFixture(t, now.Add(time.Hour), false, func(w http.ResponseWriter, r *http.Request) {})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
			return
		}
		fmt.Fprint(w, `{"ok":false,"error_code":403,"description":"Forbidden"}`)
	}))
	defer srv.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("test", srv.URL+"/bot%s/%s", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	later := now.AddDate(1, 0, 0)
	users := []model.User{}
	for i := 1000; i < 2000; i++ {
		users = append(users, model.User{TelegramID: int64(i), Username: fmt.Sprint(i), AbsUserID: fmt.Sprint(i), ExpireAt: &later})
	}
	if err := storage.DB.CreateInBatches(users, 50).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Exec("CREATE TABLE probe(n int); INSERT INTO probe VALUES(0); CREATE TRIGGER probe_users AFTER UPDATE OF id ON users BEGIN UPDATE probe SET n=n+1; END;").Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		err := runAccountLifecycleAt(bot, now)
		var n int
		if err := storage.DB.Raw("SELECT n FROM probe").Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 || err != nil {
			t.Fatalf("updates=%d err=%v", n, err)
		}
	}
	var notice model.AccountLifecycleNotice
	if err := storage.DB.First(&notice).Error; err != nil || notice.Attempts != 1 || !notice.Forbidden || notice.NextRetryAt != nil {
		t.Fatalf("unexpected delivery state: %+v %v", notice, err)
	}
}

func TestExpiryNoticeTemporaryFailureRetriesOnlyDelivery(t *testing.T) {
	now := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	lifecycleFixture(t, now.Add(time.Hour), false, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected ABS call") })
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
			return
		}
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"ok":false,"error_code":503,"description":"unavailable"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":5,"chat":{"id":2,"type":"private"}}}`)
	}))
	defer srv.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("test", srv.URL+"/bot%s/%s", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := runAccountLifecycleAt(bot, now); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int32{1, 2, 2} {
		if err := retryExpiryNotices(bot, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != want {
			t.Fatalf("minute %d: got %d calls, want %d", i, calls.Load(), want)
		}
	}
}

func TestLifecycleBackoffRetainsClaim(t *testing.T) {
	now := time.Now()
	var calls atomic.Int32
	bot := lifecycleFixture(t, now.Add(-time.Hour), false, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(503) })
	for range 2 {
		if err := runAccountLifecycleAt(bot, now); err == nil {
			t.Fatal("unexpected success")
		}
	}
	before := calls.Load()
	if err := runAccountLifecycleAt(bot, now.Add(10*time.Second)); err == nil || calls.Load() != before {
		t.Fatal("failed operation was retried too soon or marked successful")
	}
	if err := runAccountLifecycleAt(bot, now.Add(time.Minute)); err == nil || calls.Load() == before {
		t.Fatal("due operation not retried")
	}
}

func TestLegacyExpiryNullableFlags(t *testing.T) {
	for _, col := range []string{"is_whitelist", "is_suspended"} {
		t.Run(col, func(t *testing.T) {
			now := time.Now()
			bot := lifecycleFixture(t, now.Add(-time.Hour), false, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"id":"lifecycle_abs","isActive":false}`) })
			if err := storage.DB.Model(&model.User{}).Where("telegram_id=?", 2).Update(col, nil).Error; err != nil {
				t.Fatal(err)
			}
			if err := runAccountLifecycleAt(bot, now); err != nil {
				t.Fatal(err)
			}
			var u model.User
			if err := storage.DB.First(&u, "telegram_id=?", 2).Error; err != nil || !u.IsSuspended {
				t.Fatalf("expired legacy account not suspended: %v", err)
			}
		})
	}
}

func TestExpiryDefersAccountWithSettlementInProgress(t *testing.T) {
	now := time.Now()
	var calls atomic.Int32
	bot := lifecycleFixture(t, now.Add(-time.Hour), false, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"id":"lifecycle_abs","isActive":false}`)
	})
	release, err := lifecycle.ReserveScheduledAccount(2)
	if err != nil {
		t.Fatal(err)
	}
	err = runAccountLifecycleAt(bot, now)
	release()
	if !errors.Is(err, lifecycle.ErrScheduledAccountBusy) || calls.Load() != 0 {
		t.Fatal("busy account was consumed", err)
	}
	if err := runAccountLifecycleAt(bot, now); err != nil || calls.Load() == 0 {
		t.Fatal("account not retried", err)
	}
}
