package telegram

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestFastAckDoesNotOutliveFinishedTurn(t *testing.T) {
	t.Run("queued fallback", func(t *testing.T) {
		old := telegramAsyncDispatcher
		d := testTelegramDispatcher()
		telegramAsyncDispatcher = d
		defer func() { telegramAsyncDispatcher = old }()
		stop := StartDelayedCallbackAck(&tgbotapi.BotAPI{}, "ack-test")
		defer stop()
		select {
		case job := <-d.callbacks:
			stop()
			if err := job.Send(); err != nil {
				t.Fatal(err)
			}
			if _, ok := CallbackAckStates.Load("ack-test"); ok {
				t.Fatal("ack state leaked")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing fallback")
		}
	})
}

func TestAsyncAnswerSuppressesPendingAck(t *testing.T) {
	old := telegramAsyncDispatcher
	d := testTelegramDispatcher()
	telegramAsyncDispatcher = d
	defer func() { telegramAsyncDispatcher = old }()
	const id = "garden-async"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botfake/answerCallbackQuery" || r.FormValue("callback_query_id") != id || r.FormValue("text") != "灵田已刷新" {
			t.Error("wrong callback answer")
		}
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	bot := &tgbotapi.BotAPI{Token: "fake", Client: server.Client()}
	bot.SetAPIEndpoint(server.URL + "/bot%s/%s")
	stop := StartDelayedCallbackAck(bot, id)
	defer stop()
	AnswerCallback(bot, id, "灵田已刷新")
	state, ok := CallbackAckStates.Load(id)
	if !ok || !state.(*atomic.Bool).Load() {
		t.Fatal("fallback still armed")
	}
	stop()
	select {
	case job := <-d.callbacks:
		if job.Kind != "callback_answer" || job.MaxAttempts != 1 || job.Send == nil {
			t.Fatal("unexpected callback job")
		}
		if err := job.Send(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("answer not queued")
	}
}

func TestCallbackAlertDelivery(t *testing.T) {
	old := telegramAsyncDispatcher
	defer func() { telegramAsyncDispatcher = old }()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.FormValue("show_alert") != "true" || r.FormValue("callback_query_id") != "access" || r.FormValue("text") != "请先加入官方交流群" {
			t.Error("missing access alert")
		}
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	bot := &tgbotapi.BotAPI{Token: "fake", Client: server.Client()}
	bot.SetAPIEndpoint(server.URL + "/bot%s/%s")
	for _, mode := range []string{"queued", "full", "unstarted"} {
		t.Run(mode, func(t *testing.T) {
			requests.Store(0)
			d := testTelegramDispatcher()
			telegramAsyncDispatcher = d
			switch mode {
			case "full":
				d.callbacks <- TelegramAsyncJob{Kind: "occupied"}
			case "unstarted":
				telegramAsyncDispatcher = nil
			}
			AnswerCallbackAlert(bot, "access", "请先加入官方交流群")
			if mode == "queued" {
				if requests.Load() != 0 || len(d.callbacks) != 1 {
					t.Fatal("alert must wait for the callback worker")
				}
				if err := (<-d.callbacks).Send(); err != nil {
					t.Fatal(err)
				}
			}
			if requests.Load() != 1 {
				t.Fatalf("got %d requests, want one", requests.Load())
			}
		})
	}
}
