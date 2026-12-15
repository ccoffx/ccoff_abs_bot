package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const panelAttemptTimeout = 3 * time.Second

type panelMode int

const (
	panelReceipt panelMode = iota
	panelNavigation
	panelConfirm
)

type panelKey struct {
	chat    int64
	message int
}

// A per-message chain covers both asynchronous refreshes and edits that must
// succeed before the caller can enable a confirmation. Waiting for a predecessor
// never occupies a network slot. Backpressure bounds queued goroutines.
type panelQueue struct {
	mu               sync.Mutex
	tails            map[panelKey]chan struct{}
	pending, sending chan struct{}
}

func newPanelQueue() *panelQueue {
	return &panelQueue{
		tails:   make(map[panelKey]chan struct{}),
		pending: make(chan struct{}, 128),
		sending: make(chan struct{}, 8),
	}
}

func (q *panelQueue) submit(key panelKey, mode panelMode, edit func() error) error {
	start := time.Now()
	q.pending <- struct{}{}
	done := make(chan struct{})
	q.mu.Lock()
	prev := q.tails[key]
	q.tails[key] = done
	q.mu.Unlock()

	run := func() (err error) {
		defer func() {
			q.mu.Lock()
			if q.tails[key] == done {
				delete(q.tails, key)
			}
			close(done)
			q.mu.Unlock()
			<-q.pending
			if v := recover(); v != nil {
				err = fmt.Errorf("panel edit panic: %v", v)
			}
		}()
		if prev != nil {
			<-prev
		}
		q.sending <- struct{}{}
		defer func() { <-q.sending }()
		queued := time.Since(start)
		err = retryPanelEdit(func() error {
			// Check again before a retry: a slow navigation request may
			// have become obsolete while waiting for the first response.
			if mode == panelNavigation {
				q.mu.Lock()
				superseded := q.tails[key] != done
				q.mu.Unlock()
				if superseded {
					return nil
				}
			}
			return edit()
		})
		if elapsed := time.Since(start); elapsed >= CallbackHandleSlowThreshold {
			log.Printf("Telegram 面板刷新缓慢: chat=%d message=%d queue=%s duration=%s", key.chat, key.message, queued, elapsed)
		}
		return err
	}
	if mode == panelConfirm {
		return run()
	}
	go func() {
		if err := run(); err != nil {
			log.Printf("编辑面板失败: chat=%d message=%d err=%s", key.chat, key.message, textfmt.FormatTelegramSendError(err))
		}
	}()
	return nil
}

// Limit only interactive edits, including response decoding. Background board
// edits and ordinary sends keep their existing budgets.
type panelClient struct {
	ctx    context.Context
	client tgbotapi.HTTPClient
}

func (c panelClient) Do(req *http.Request) (*http.Response, error) {
	return c.client.Do(req.WithContext(c.ctx))
}

func sendPanelEdit(bot *tgbotapi.BotAPI, prepared tgbotapi.Chattable) error {
	ctx, cancel := context.WithTimeout(context.Background(), panelAttemptTimeout)
	defer cancel()
	copyBot := *bot
	copyBot.Client = panelClient{ctx, bot.Client}
	_, err := copyBot.Send(prepared)
	return err
}

func retryPanelEdit(send func() error) error {
	err := send()
	var netErr net.Error
	var apiErr *tgbotapi.Error
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		(errors.As(err, &netErr) && netErr.Timeout()) ||
		(errors.As(err, &apiErr) && apiErr.Code >= 500 && apiErr.Code < 600) {
		// Only replay the same edit, never its originating business action.
		err = send()
	}
	if IsTelegramMessageNotModifiedError(err) {
		return nil
	}
	return err
}

func editPanel(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup, mode panelMode) error {
	edit := tgbotapi.NewEditMessageText(chatID, messageID, text)
	edit.ParseMode = "Markdown"
	edit.ReplyMarkup = &markup
	prepared := PrepareCopyable(edit)
	send := func() error { return sendPanelEdit(bot, prepared) }
	if telegramAsyncDispatcher == nil || telegramAsyncDispatcher.panels == nil {
		return retryPanelEdit(send)
	}
	return telegramAsyncDispatcher.panels.submit(panelKey{chatID, messageID}, mode, send)
}

// EditMenuPanelAndWait preserves delivery-dependent session transitions.
func EditMenuPanelAndWait(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup) error {
	return editPanel(bot, chatID, messageID, text, markup, panelConfirm)
}
