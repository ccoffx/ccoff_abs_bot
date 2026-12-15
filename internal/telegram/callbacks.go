package telegram

import (
	"log"
	"strings"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/metrics"
	"ccoff-abs-bot/internal/textfmt"
)

const callbackAlertTextMaxRunes = 200

func FormatCallbackAlertText(text string) string {
	formatted := textfmt.FormatDiagnosticTextForDisplay(text)
	if formatted == "" {
		return "操作已处理"
	}
	runes := []rune(formatted)
	if len(runes) <= callbackAlertTextMaxRunes {
		return formatted
	}
	if callbackAlertTextMaxRunes <= 3 {
		return string(runes[:callbackAlertTextMaxRunes])
	}
	return string(runes[:callbackAlertTextMaxRunes-3]) + "..."
}

// AnswerCallback queues only the Telegram acknowledgement. The caller keeps
// ownership of ordered business operations and panel edits.
func AnswerCallback(bot *tgbotapi.BotAPI, id, text string) {
	queueCallbackAnswer(bot, tgbotapi.NewCallback(id, FormatCallbackAlertText(text)))
}

func AnswerCallbackAlert(bot *tgbotapi.BotAPI, id, text string) {
	cb := tgbotapi.NewCallback(id, FormatCallbackAlertText(text))
	cb.ShowAlert = true
	queueCallbackAnswer(bot, cb)
}

func queueCallbackAnswer(bot *tgbotapi.BotAPI, cb tgbotapi.CallbackConfig) {
	// Suppress a pending "processing" acknowledgement before the worker runs.
	markCallbackAnswered(cb.CallbackQueryID)
	send := func() error {
		_, err := bot.Request(cb)
		if IsOldTelegramCallbackError(err) {
			return nil
		}
		return err
	}
	if telegramAsyncDispatcher != nil && EnqueueTelegramAsync(TelegramAsyncJob{
		Kind: "callback_answer", Priority: TelegramAsyncPriorityCallback, MaxAttempts: 1, Send: send,
	}) {
		return
	}
	// Preserve feedback when the queue is full or has not started yet.
	if err := send(); err != nil {
		log.Printf("⚠️ 回答 callback 失败: err=%s", textfmt.FormatTelegramSendError(err))
	}
}

func markCallbackAnswered(callbackID string) {
	if strings.TrimSpace(callbackID) == "" {
		return
	}
	stateValue, ok := CallbackAckStates.Load(callbackID)
	if !ok {
		return
	}
	if state, ok := stateValue.(*atomic.Bool); ok {
		state.Store(true)
	}
}

func IsOldTelegramCallbackError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "query is too old") ||
		strings.Contains(text, "response timeout expired") ||
		strings.Contains(text, "query id is invalid")
}

// StartDelayedCallbackAck schedules a single fallback without keeping a sleeping
// goroutine per request. The caller cancels the timer on completion.
func StartDelayedCallbackAck(bot *tgbotapi.BotAPI, id string) func() {
	if bot == nil || id == "" {
		return func() {}
	}
	state := &atomic.Bool{}
	if _, loaded := CallbackAckStates.LoadOrStore(id, state); loaded {
		return func() {}
	}
	timer := time.AfterFunc(CallbackFastAckDelay, func() {
		if state.Load() {
			return
		}
		EnqueueTelegramAsync(TelegramAsyncJob{Kind: "callback_ack", Priority: TelegramAsyncPriorityCallback, MaxAttempts: 1, Send: func() error {
			if !state.CompareAndSwap(false, true) {
				return nil
			}
			metrics.RecordCallbackFastAck()
			_, err := bot.Request(tgbotapi.NewCallback(id, "操作处理中"))
			if IsOldTelegramCallbackError(err) {
				return nil
			}
			return err
		}})
	})
	return func() {
		state.Store(true)
		timer.Stop()
		CallbackAckStates.CompareAndDelete(id, state)
	}
}
