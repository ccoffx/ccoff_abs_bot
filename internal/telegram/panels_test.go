package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestPanelQueueOrderingAndIsolation(t *testing.T) {
	q := newPanelQueue()
	key := panelKey{1, 42}
	block := make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	defer release()
	started := make(chan struct{})
	var mu sync.Mutex
	var order []string
	record := func(name string) func() error {
		return func() error {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, name)
			return nil
		}
	}
	q.submit(key, panelNavigation, func() error {
		select {
		case <-started:
			return record("stale retry")()
		default:
			close(started)
		}
		<-block
		record("first")()
		return context.DeadlineExceeded
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first edit never started")
	}
	q.submit(key, panelNavigation, record("obsolete"))
	q.submit(key, panelReceipt, record("purchase"))
	q.submit(key, panelReceipt, record("harvest"))
	independent := make(chan struct{})
	q.submit(panelKey{2, 42}, panelNavigation, func() error { close(independent); return nil })
	select {
	case <-independent:
	case <-time.After(time.Second):
		t.Fatal("unrelated chat blocked")
	}
	release()
	expected := errors.New("confirmation unavailable")
	err := q.submit(key, panelConfirm, func() error { record("confirmation")(); return expected })
	if !errors.Is(err, expected) {
		t.Fatal("missing confirmation error", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(order, []string{"first", "purchase", "harvest", "confirmation"}) {
		t.Fatal(order)
	}
}

func TestPanelRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		attempts int
		success  bool
	}{
		{"timeout", context.DeadlineExceeded, 2, true},
		{"lost response", io.ErrUnexpectedEOF, 2, true},
		{"gateway", &tgbotapi.Error{Code: 502}, 2, true},
		{"no change", &tgbotapi.Error{Code: 400, Message: "message is not modified"}, 1, true},
		{"flood", &tgbotapi.Error{Code: 429}, 1, false},
		{"bad input", &tgbotapi.Error{Code: 400}, 1, false},
		{"cancelled", context.Canceled, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			err := retryPanelEdit(func() error {
				attempts++
				if attempts == 1 {
					return tc.err
				}
				return nil
			})
			if attempts != tc.attempts || (err == nil) != tc.success {
				t.Fatalf("attempts=%d err=%v", attempts, err)
			}
		})
	}
}

type panelHTTPProbe func(*http.Request) (*http.Response, error)

func (f panelHTTPProbe) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestPanelAttemptDeadlineAndStableBody(t *testing.T) {
	var bodies []string
	bot := &tgbotapi.BotAPI{Token: "test", Client: panelHTTPProbe(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 3*time.Second || r.URL.Path != "/bottest/editMessageText" {
			t.Error("missing edit deadline or wrong endpoint")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			return nil, context.DeadlineExceeded
		}
		return nil, fmt.Errorf("second failure: %w", context.DeadlineExceeded)
	})}
	bot.SetAPIEndpoint("https://telegram.invalid/bot%s/%s")
	err := EditMenuPanelAndWait(bot, 1, 42, "test", NewInlineKeyboardMarkup())
	if !errors.Is(err, context.DeadlineExceeded) || len(bodies) != 2 || bodies[0] != bodies[1] {
		t.Fatalf("unexpected retry: calls=%d err=%v", len(bodies), err)
	}
}

func TestCallbackCapacityIsIndependent(t *testing.T) {
	d := testTelegramDispatcher()
	for _, priority := range []telegramAsyncPriority{TelegramAsyncPriorityHigh, TelegramAsyncPriorityNormal, TelegramAsyncPriorityLow, TelegramAsyncPriorityCallback} {
		if !d.enqueue(TelegramAsyncJob{Kind: "test", Priority: priority, Send: func() error { return nil }}) {
			t.Fatal("queue unavailable", priority)
		}
	}
	if len(d.callbacks) != 1 || d.length() != 4 {
		t.Fatal("callback was not isolated")
	}
}
