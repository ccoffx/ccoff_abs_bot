package app

import (
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/metrics"
	"ccoff-abs-bot/internal/telegram"
)

// Reservations include queued, blocked and running callbacks. Only ready heads
// enter the worker channel, which therefore always has room for their dispatch.
var callbackJobs = sync.OnceValue(func() chan func() {
	jobs := make(chan func(), 256)
	for range 12 {
		go func() {
			for job := range jobs {
				job()
			}
		}()
	}
	return jobs
})

func enqueueCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, updateID int) {
	jobs := callbackJobs()
	turn := reserveCallback(cb.From.ID, cap(jobs))
	if turn == nil {
		metrics.CallbackRejected()
		telegram.EnqueueTelegramAsync(telegram.TelegramAsyncJob{Kind: "callback_busy", Priority: telegram.TelegramAsyncPriorityCallback, MaxAttempts: 1, Send: func() error {
			_, err := bot.Request(tgbotapi.NewCallback(cb.ID, "当前系统繁忙，请稍后重试。"))
			return err
		}})
		return
	}
	queuedAt := time.Now()
	stopAck := telegram.StartDelayedCallbackAck(bot, cb.ID)
	turn.whenReady(func() { jobs <- func() { defer stopAck(); handleQueuedCallback(bot, cb, turn, queuedAt, updateID) } })
}
