package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestOnlyConfirmedUnavailableMessagesCanBeReplaced(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		unavailable bool
	}{
		{"no error", nil, false},
		{"timeout", context.DeadlineExceeded, false},
		{"untyped error", errors.New("message to edit not found"), false},
		{"rate limit", &tgbotapi.Error{Code: 429, Message: "Too Many Requests"}, false},
		{"server error", &tgbotapi.Error{Code: 502, Message: "Bad Gateway"}, false},
		{"invalid text", &tgbotapi.Error{Code: 400, Message: "can't parse entities"}, false},
		{"unchanged", &tgbotapi.Error{Code: 400, Message: "message is not modified"}, false},
		{"missing pointer", &tgbotapi.Error{Code: 400, Message: "message to edit not found"}, true},
		{"uneditable value", tgbotapi.Error{Code: 400, Message: "message can't be edited"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.err
			if err != nil {
				err = fmt.Errorf("update panel: %w", err)
			}
			if got := IsTelegramMessageUnavailableForEdit(err); got != tc.unavailable {
				t.Fatalf("unavailable=%t want=%t error=%v", got, tc.unavailable, err)
			}
		})
	}
}

func TestShowHTMLCardReplacesOnlyUnavailableMessage(t *testing.T) {
	for _, test := range []struct {
		name      string
		response  string
		messageID int
		wantSend  int32
		wantErr   bool
	}{
		{"unchanged", `{"ok":false,"error_code":400,"description":"message is not modified"}`, 42, 0, false},
		{"rate limited", `{"ok":false,"error_code":429,"description":"Too Many Requests"}`, 0, 0, true},
		{"invalid markup", `{"ok":false,"error_code":400,"description":"can't parse entities"}`, 0, 0, true},
		{"missing message", `{"ok":false,"error_code":400,"description":"message to edit not found"}`, 99, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(request.URL.Path, "/getMe"):
					fmt.Fprint(writer, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test"}}`)
				case strings.HasSuffix(request.URL.Path, "/editMessageText"):
					fmt.Fprint(writer, test.response)
				case strings.HasSuffix(request.URL.Path, "/sendMessage"):
					sends.Add(1)
					fmt.Fprint(writer, `{"ok":true,"result":{"message_id":99}}`)
				default:
					t.Errorf("unexpected request: %s", request.URL.Path)
					writer.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			id, err := ShowHTMLCard(bot, 1, 42, "<b>Card</b>", tgbotapi.NewInlineKeyboardMarkup())
			if id != test.messageID || (err != nil) != test.wantErr || sends.Load() != test.wantSend {
				t.Fatalf("message ID=%d, sends=%d, error=%v", id, sends.Load(), err)
			}
		})
	}
}
