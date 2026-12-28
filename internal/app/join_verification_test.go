package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/joinverify"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestMenuCommandChecksGroupOncePerClick(t *testing.T) {
	setupTreasureTestDB(t)
	config.AppConfig.NoticeGroupID = -100
	defer telegram.ClearSession(1)
	var mu sync.Mutex
	var checks, replies, denied int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch telegramEndpointFromRequest(r) {
		case "getMe":
			fmt.Fprint(w, `{"ok":true,"result":{"id":999,"is_bot":true}}`)
		case "getChatMember":
			checks++
			status := "member"
			if checks > 1 {
				status = "left"
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"status":%q}}`, status)
		case "answerCallbackQuery":
			if r.FormValue("show_alert") == "true" {
				denied++
			}
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		case "sendMessage":
			if strings.Contains(r.FormValue("text"), "服务器实时线路") {
				replies++
			}
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":2,"chat":{"id":1}}}`)
		default:
			t.Errorf("unexpected method: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		cb := &tgbotapi.CallbackQuery{ID: fmt.Sprint(i), From: &tgbotapi.User{ID: 1}, Data: "menu:cmd:lines",
			Message: &tgbotapi.Message{MessageID: 1, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}}}
		handleQueuedCallback(bot, cb, nil, time.Now(), i)
	}
	mu.Lock()
	defer mu.Unlock()
	if checks != 2 || replies != 1 || denied != 1 {
		t.Fatalf("two clicks with a leave in between: checks=%d replies=%d denied=%d", checks, replies, denied)
	}
}

func TestChannelVerificationGatesMessagesAndHistoricCallbacks(t *testing.T) {
	setupTreasureTestDB(t)
	if err := storage.DB.AutoMigrate(&model.JoinVerification{}, &model.JoinVerificationPrompt{}, &model.JoinVerificationEvent{}, &model.JoinVerificationGroupActivity{}, &model.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	previous := joinVerification
	t.Cleanup(func() { joinVerification = previous })
	config.AppConfig.NoticeGroupID = -100
	var mu sync.Mutex
	muted, following := false, false
	var memberCalls int
	var privateVerificationEntries []string
	acks := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		mu.Lock()
		defer mu.Unlock()
		var result any = true
		switch method {
		case "getMe":
			result = map[string]any{"id": 999, "is_bot": true, "first_name": "test", "username": "testbot"}
		case "getChatMember":
			memberCalls++
			if r.Form.Get("chat_id") == "-200" {
				status := "left"
				if following {
					status = "member"
				}
				result = map[string]any{"status": status}
			} else {
				status := "member"
				if muted {
					status = "restricted"
				}
				result = map[string]any{"status": status, "is_member": true}
			}
		case "getChat":
			result = map[string]any{"type": "supergroup", "permissions": map[string]bool{"can_send_messages": true}}
		case "restrictChatMember":
			muted = strings.Contains(r.Form.Get("permissions"), `"can_send_messages":false`)
		case "sendMessage":
			if r.Form.Get("chat_id") == "1" && strings.Contains(r.Form.Get("reply_markup"), "?start=jv_") {
				privateVerificationEntries = append(privateVerificationEntries, r.Form.Get("reply_markup"))
			}
			result = map[string]any{"message_id": 123, "chat": map[string]any{"id": 1, "type": "private"}}
		case "answerCallbackQuery":
			acks <- r.Form.Get("text")
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	joinVerification = joinverify.New(storage.DB, bot, -100, -200, 999, "https://t.me/example", nil, "testbot")
	// Discussion forwards and chat identities must never become verification
	// subjects or business commands, even when Telegram supplies a fake From.
	for i, msg := range []*tgbotapi.Message{
		{From: &tgbotapi.User{ID: 777000, IsBot: true}, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}, Text: "积分抽奖"},
		{From: &tgbotapi.User{ID: 1087968824}, SenderChat: &tgbotapi.Chat{ID: -200, Type: "channel"}, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}, Text: "积分抽奖"},
		{From: &tgbotapi.User{ID: 777000}, IsAutomaticForward: true, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}, Text: "积分抽奖"},
		{From: &tgbotapi.User{ID: 1087968824}, SenderChat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}, Text: "积分抽奖"},
	} {
		msg.MessageID = i + 1
		jobs := make(chan telegramMessageJob, 1)
		dispatchTelegramUpdate(bot, jobs, tgbotapi.Update{Message: msg})
		if len(jobs) != 0 {
			t.Fatal("non-user message entered business queue")
		}
		handleInteractiveMessage(bot, msg)
	}
	joinVerification.Sweep()
	var nonUserRecords int64
	var activity model.JoinVerificationGroupActivity
	if err := storage.DB.First(&activity, "group_id = ?", -100).Error; err != nil || activity.LastMessageID != 4 {
		t.Fatalf("non-user messages did not update the group's message position: %+v err=%v", activity, err)
	}
	if err := storage.DB.Model(&model.JoinVerification{}).Count(&nonUserRecords).Error; err != nil || nonUserRecords != 0 {
		t.Fatalf("non-user message triggered verification: count=%d err=%v", nonUserRecords, err)
	}
	telegram.ClearSession(1)
	defer telegram.ClearSession(1)
	handleInteractiveMessage(bot, &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, Text: "/start"})
	var count int64
	storage.DB.Model(&model.JoinVerification{}).Count(&count)
	if count != 0 {
		t.Fatal("plain /start should keep onboarding available")
	}
	// Non-text messages cannot bypass a business session's verification gate.
	telegram.GetSession(1).SetStep("WAITING_REG_USER")
	handleInteractiveMessage(bot, &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}})
	if telegram.GetSession(1).GetStep() != "WAITING_REG_USER" {
		t.Fatal("non-text message entered business handling")
	}
	telegram.ClearSession(1)
	handleInteractiveMessage(bot, &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, Text: "注册账户"})
	var record model.JoinVerification
	if err = storage.DB.First(&record, "user_id = ?", 1).Error; err != nil || record.State != "pending" {
		t.Fatalf("message bypassed verification: %+v %v", record, err)
	}
	if telegram.GetSession(1).GetStep() != "IDLE" {
		t.Fatal("unverified message entered business session")
	}
	mu.Lock()
	entryCount := len(privateVerificationEntries)
	mu.Unlock()
	if entryCount != 2 {
		t.Fatalf("blocked private messages must include verification buttons, got %d", entryCount)
	}
	send := func(data string, chatID int64) string {
		t.Helper()
		dispatchTelegramUpdate(bot, nil, tgbotapi.Update{CallbackQuery: &tgbotapi.CallbackQuery{ID: fmt.Sprintf("cb-%d", time.Now().UnixNano()), From: &tgbotapi.User{ID: 1}, Data: data, Message: &tgbotapi.Message{MessageID: 123, Chat: &tgbotapi.Chat{ID: chatID, Type: "private"}}}})
		var ack string
		select {
		case ack = <-acks:
		case <-time.After(3 * time.Second):
			t.Fatal("callback was not acknowledged")
		}
		unlock := telegram.LockUser(1)
		unlock() // Wait for callback defers before restoring test globals.
		return ack
	}
	if got := send("menu:account", 1); !strings.Contains(got, "验证") {
		t.Fatalf("historic panel bypassed gate: %s", got)
	}
	if got := send("lottery_enter:1:1", 1); !strings.Contains(got, "验证") {
		t.Fatalf("lottery confirmation bypassed follow gate: %s", got)
	}
	mu.Lock()
	entryCount = len(privateVerificationEntries)
	mu.Unlock()
	if entryCount != 4 {
		t.Fatalf("blocked historic callbacks must send verification buttons, got %d", entryCount)
	}
	mu.Lock()
	following = true
	mu.Unlock()
	if got := send(joinverify.CallbackPrefix+record.Round, -100); !strings.Contains(got, "无效") {
		t.Fatalf("group callback was accepted: %s", got)
	}
	// Both reusable private entries must open the current panel before the
	// business gate, even after channel subscription has been detected.
	for _, text := range []string{"/start jv_continue", "入群验证"} {
		entry := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, Text: text}
		if handlePrivateStartFastPath(bot, entry) {
			t.Fatal("verification entry consumed by main menu")
		}
		handleInteractiveMessage(bot, entry)
		var latest model.JoinVerification
		if err := storage.DB.First(&latest, "user_id = ?", 1).Error; err != nil || latest.PrivateMessageID != 123 || latest.Confirmed || latest.Round != record.Round || !latest.Deadline.Equal(record.Deadline) {
			t.Fatalf("private entry failed or bypassed confirmation: %+v %v", latest, err)
		}
	}
	start := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, Text: "/start jv_" + record.Round}
	if handlePrivateStartFastPath(bot, start) {
		t.Fatal("verification start consumed by main menu fast path")
	}
	handleInteractiveMessage(bot, start)
	if got := send(joinverify.CallbackPrefix+record.Round, 1); !strings.Contains(got, "验证通过") {
		t.Fatalf("verification callback could not bypass business gate: %s", got)
	}
	mu.Lock()
	before := memberCalls
	mu.Unlock()
	send("menu:account", 1)
	handleInteractiveMessage(bot, &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, Text: "药园"})
	mu.Lock()
	defer mu.Unlock()
	if memberCalls != before {
		t.Fatalf("verified interactions made %d extra member requests", memberCalls-before)
	}

}

func TestGroupActivityDoesNotBlockPollingWhenDatabaseIsBusy(t *testing.T) {
	setupTreasureTestDB(t)
	if err := storage.DB.AutoMigrate(&model.JoinVerificationGroupActivity{}); err != nil {
		t.Fatal(err)
	}
	previous := joinVerification
	t.Cleanup(func() { joinVerification = previous })
	joinVerification = joinverify.New(storage.DB, nil, -100, -200, 999, "https://t.me/example", nil, "testbot")
	sqlDB, err := storage.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	// Hold the only connection: even a bounded synchronous write would delay
	// polling. Neither the group observation nor the next private message waits.
	tx, err := sqlDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	jobs := make(chan telegramMessageJob, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		dispatchTelegramUpdate(nil, jobs, tgbotapi.Update{Message: &tgbotapi.Message{
			MessageID: 10, From: &tgbotapi.User{ID: 777000, IsBot: true},
			Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}, Text: "group traffic",
		}})
		dispatchTelegramUpdate(nil, jobs, tgbotapi.Update{Message: &tgbotapi.Message{
			MessageID: 1, From: &tgbotapi.User{ID: 1},
			Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, Text: "注册账户",
		}})
	}()
	blocked := false
	select {
	case <-done:
	case <-time.After(time.Second):
		blocked = true
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Release any synchronous implementation before cleaning up shared state.
	<-done
	if len(jobs) != 1 {
		t.Fatalf("subsequent private message was not queued: %d", len(jobs))
	}
	(<-jobs).turn.finish()
	if blocked {
		t.Fatal("group activity tracking blocked polling on a busy database")
	}
}
