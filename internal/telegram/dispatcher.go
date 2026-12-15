package telegram

import (
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/metrics"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	telegramAsyncWorkers       = 4
	callbackWorkers            = 4
	telegramAsyncQueueCapacity = 1024
	telegramAsyncMaxAttempts   = 2
)

type telegramAsyncPriority int

const (
	TelegramAsyncPriorityLow telegramAsyncPriority = iota
	TelegramAsyncPriorityNormal
	TelegramAsyncPriorityHigh
	TelegramAsyncPriorityCallback
)

type TelegramAsyncJob struct {
	Kind        string
	DedupeKey   string
	Priority    telegramAsyncPriority
	MaxAttempts int
	Send        func() error
}

type telegramDispatcher struct {
	panels    *panelQueue
	callbacks chan TelegramAsyncJob
	high      chan TelegramAsyncJob
	normal    chan TelegramAsyncJob
	low       chan TelegramAsyncJob

	mu     sync.Mutex
	dedupe map[string]struct{}
}

var telegramAsyncDispatcher *telegramDispatcher

func StartTelegramDispatcher(bot *tgbotapi.BotAPI) {
	if bot == nil || telegramAsyncDispatcher != nil {
		return
	}

	d := &telegramDispatcher{
		panels:    newPanelQueue(),
		callbacks: make(chan TelegramAsyncJob, 128),
		high:      make(chan TelegramAsyncJob, telegramAsyncQueueCapacity/4),
		normal:    make(chan TelegramAsyncJob, telegramAsyncQueueCapacity/2),
		low:       make(chan TelegramAsyncJob, telegramAsyncQueueCapacity/4),
		dedupe:    make(map[string]struct{}),
	}
	telegramAsyncDispatcher = d
	metrics.RecordTelegramSendQueueState(0, d.capacity())

	for i := 0; i < telegramAsyncWorkers; i++ {
		go d.worker(i + 1)
	}
	for i := range callbackWorkers {
		go func() {
			for job := range d.callbacks {
				d.process(telegramAsyncWorkers+i+1, job)
			}
		}()
	}
	log.Printf("✅ Telegram 异步发送调度器已启动: workers=%d callback_workers=%d capacity=%d", telegramAsyncWorkers, callbackWorkers, d.capacity())
}

// EnqueueTelegramAsync accepts queued jobs and duplicates already in flight.
// False means no job will run, so callers may perform a synchronous fallback.
func EnqueueTelegramAsync(job TelegramAsyncJob) bool {
	if telegramAsyncDispatcher == nil || job.Send == nil {
		metrics.RecordAsyncTelegramDropped()
		return false
	}
	return telegramAsyncDispatcher.enqueue(job)
}

func (d *telegramDispatcher) enqueue(job TelegramAsyncJob) bool {
	if strings.TrimSpace(job.Kind) == "" {
		job.Kind = "telegram_async"
	}
	if job.MaxAttempts <= 0 {
		job.MaxAttempts = telegramAsyncMaxAttempts
	}

	if job.DedupeKey != "" {
		d.mu.Lock()
		defer d.mu.Unlock()
		if _, exists := d.dedupe[job.DedupeKey]; exists {
			return true
		}
	}

	ch := d.channel(job.Priority)
	select {
	case ch <- job:
		if job.DedupeKey != "" {
			d.dedupe[job.DedupeKey] = struct{}{}
		}
		metrics.RecordAsyncTelegramEnqueued()
		metrics.RecordTelegramSendQueueState(d.length(), d.capacity())
		return true
	default:
		metrics.RecordAsyncTelegramDropped()
		metrics.RecordTelegramSendQueueState(d.length(), d.capacity())
		log.Printf("⚠️ Telegram 异步发送队列已满，丢弃通知: kind=%s priority=%d", textfmt.FormatPlainValue(job.Kind), job.Priority)
		return false
	}
}

func (d *telegramDispatcher) channel(priority telegramAsyncPriority) chan TelegramAsyncJob {
	switch priority {
	case TelegramAsyncPriorityCallback:
		return d.callbacks
	case TelegramAsyncPriorityHigh:
		return d.high
	case TelegramAsyncPriorityLow:
		return d.low
	default:
		return d.normal
	}
}

func (d *telegramDispatcher) length() int {
	return len(d.callbacks) + len(d.high) + len(d.normal) + len(d.low)
}

func (d *telegramDispatcher) capacity() int {
	return cap(d.callbacks) + cap(d.high) + cap(d.normal) + cap(d.low)
}

func (d *telegramDispatcher) releaseDedupe(key string) {
	if key == "" {
		return
	}
	d.mu.Lock()
	delete(d.dedupe, key)
	d.mu.Unlock()
}

func (d *telegramDispatcher) worker(workerID int) {
	for {
		d.process(workerID, d.nextJob())
	}
}

func (d *telegramDispatcher) process(workerID int, job TelegramAsyncJob) {
	metrics.RecordTelegramSendQueueState(d.length(), d.capacity())
	d.runJob(workerID, job)
	d.releaseDedupe(job.DedupeKey)
	metrics.RecordTelegramSendQueueState(d.length(), d.capacity())
}

func (d *telegramDispatcher) nextJob() TelegramAsyncJob {
	for {
		select {
		case job := <-d.high:
			return job
		default:
		}
		select {
		case job := <-d.normal:
			return job
		default:
		}
		select {
		case job := <-d.high:
			return job
		case job := <-d.normal:
			return job
		case job := <-d.low:
			return job
		}
	}
}

func (d *telegramDispatcher) runJob(workerID int, job TelegramAsyncJob) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err := fmt.Errorf("telegram async job panicked: %s", textfmt.FormatPlainValue(recovered))
			metrics.RecordAsyncTelegramFailed(err)
			log.Printf("⚠️ Telegram 异步任务发生 panic，已恢复: worker=%d kind=%s err=%s\nstack:\n%s", workerID, textfmt.FormatPlainValue(job.Kind), textfmt.FormatTelegramSendError(err), debug.Stack())
		}
	}()
	attempts := job.MaxAttempts
	for attempt := 1; attempt <= attempts; attempt++ {
		err := job.Send()
		if err == nil || IsTelegramMessageNotModifiedError(err) {
			metrics.RecordAsyncTelegramOK()
			return
		}

		if attempt >= attempts || !isRetryableTelegramAsyncError(err) {
			metrics.RecordAsyncTelegramFailed(err)
			log.Printf("⚠️ Telegram 异步发送失败: worker=%d kind=%s attempt=%d err=%s", workerID, textfmt.FormatPlainValue(job.Kind), attempt, textfmt.FormatTelegramSendError(err))
			return
		}

		metrics.RecordAsyncTelegramRetried()
		sleep := telegramAsyncRetryDelay(err, attempt)
		log.Printf("⚠️ Telegram 异步发送准备重试: worker=%d kind=%s attempt=%d sleep=%s err=%s", workerID, textfmt.FormatPlainValue(job.Kind), attempt, sleep, textfmt.FormatTelegramSendError(err))
		time.Sleep(sleep)
	}
}

func isRetryableTelegramAsyncError(err error) bool {
	if err == nil {
		return false
	}
	var tgErr *tgbotapi.Error
	if errors.As(err, &tgErr) {
		if tgErr.Code == 429 || tgErr.Code >= 500 {
			return true
		}
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "timeout") ||
		strings.Contains(text, "deadline exceeded") ||
		strings.Contains(text, "bad gateway") ||
		strings.Contains(text, "connection reset") ||
		strings.Contains(text, "temporary") ||
		strings.Contains(text, "i/o timeout")
}

func telegramAsyncRetryDelay(err error, attempt int) time.Duration {
	var tgErr *tgbotapi.Error
	if errors.As(err, &tgErr) && tgErr.RetryAfter > 0 {
		return time.Duration(tgErr.RetryAfter) * time.Second
	}
	if attempt <= 1 {
		return 500 * time.Millisecond
	}
	return time.Duration(attempt) * time.Second
}
