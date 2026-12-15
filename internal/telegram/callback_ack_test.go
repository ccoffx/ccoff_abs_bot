package telegram

import (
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
		case job := <-d.high:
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
