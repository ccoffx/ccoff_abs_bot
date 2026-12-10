package app

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

func TestDeniedBookRequestPricePreservesUserDraft(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	session := telegram.GetSession(2)

	for _, step := range []string{"WAITING_MARKET_NAME", "WAITING_BOOK_LINK"} {
		session.SetStep(step)
		before := len(*requests)
		handleInteractiveMessage(bot, &tgbotapi.Message{
			From: &tgbotapi.User{ID: 2}, Chat: &tgbotapi.Chat{ID: 2, Type: "private"}, Text: "求书价格",
		})
		if telegram.GetSession(2) != session || session.GetStep() != step || session.GetTemp("market_name") != "" {
			t.Fatalf("denied price command changed the user's draft at step %s", step)
		}
		if len(*requests) != before+1 || !strings.Contains((*requests)[before].fields["text"], "权限不足") {
			t.Fatalf("expected a permission denial at step %s", step)
		}
	}

	handleInteractiveMessage(bot, &tgbotapi.Message{
		From: &tgbotapi.User{ID: 2}, Chat: &tgbotapi.Chat{ID: 2, Type: "private"}, Text: "https://www.ximalaya.com/album/123456",
	})
	if session.GetStep() != "WAITING_BOOK_CONFIRM" {
		t.Fatal("expected the existing book request to advance to confirmation")
	}
}

func TestBookRequestPriceTakesPrecedenceOverMarketplaceDraft(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	session := telegram.GetSession(1)
	session.SetStep("WAITING_MARKET_NAME")

	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, Text: "求书价格"}
	before := len(*requests)
	client := bot.Client
	failed := false
	bot.Client = &http.Client{Transport: messageObserverTransport(func(req *http.Request) (*http.Response, error) {
		if !failed {
			failed = true
			return nil, errors.New("Telegram price prompt delivery unavailable")
		}
		return client.Do(req)
	})}
	handleInteractiveMessage(bot, msg)
	bot.Client = client
	if !failed || telegram.FindSession(1) != session || session.GetStep() != "WAITING_MARKET_NAME" {
		t.Fatal("failed price prompt delivery replaced the existing draft")
	}
	if len(*requests) != before+1 || !strings.Contains((*requests)[before].fields["text"], "设置提示发送失败") {
		t.Fatal("failed price prompt delivery did not notify the administrator")
	}
	handleInteractiveMessage(bot, msg)
	if current := telegram.GetSession(1); current.GetStep() != bookRequestPriceInputStep || current.GetTemp("market_name") != "" {
		t.Fatal("marketplace draft intercepted the book request price command")
	}

	msg.Text = "17"
	msg.ReplyToMessage = &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self}
	handleInteractiveMessage(bot, msg)
	if price, err := books.BookRequestPrice(storage.DB); err != nil || price != 17 {
		t.Fatalf("book request price = %d (%v), want 17", price, err)
	}
}

func TestBookRequestPriceMenuKeepsDraftWhenPromptFails(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	client := bot.Client
	for _, step := range []string{"WAITING_MARKET_SECRETS", groupAdminInputStep} {
		t.Run(step, func(t *testing.T) {
			draft := telegram.GetSession(1)
			draft.SetStep(step)
			draft.SetTemp("draft", "original")
			failed := false
			bot.Client = &http.Client{Transport: messageObserverTransport(func(req *http.Request) (*http.Response, error) {
				if !failed && strings.HasSuffix(req.URL.Path, "/sendMessage") {
					failed = true
					return nil, errors.New("Telegram price prompt delivery unavailable")
				}
				return client.Do(req)
			})}
			cb := groupReplyAdminCallback("unused")
			cb.ID, cb.Data = step, "admin:cmd:book_price"
			dispatchTelegramUpdate(bot, nil, tgbotapi.Update{CallbackQuery: cb})
			barrier := reserveUserUpdate(cb.From.ID)
			defer barrier.finish()
			select {
			case <-barrier.ready:
			case <-time.After(3 * time.Second):
				t.Fatal("price menu callback did not finish")
			}
			bot.Client = client
			if !failed || telegram.FindSession(1) != draft || draft.GetStep() != step || draft.GetTemp("draft") != "original" {
				t.Fatal("failed price prompt from the menu changed the existing draft")
			}
			if got := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(got, "设置提示发送失败") {
				t.Fatalf("expected a price prompt delivery error, got %q", got)
			}
		})
	}
}

func TestBookRequestPriceRequiresReplyToLatestPrompt(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	handleInteractiveMessage(bot, groupReplyAdminMessage("求书价格"))
	oldPrompt := &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self, Text: (*requests)[len(*requests)-1].fields["text"]}
	handleInteractiveMessage(bot, groupReplyAdminMessage("求书价格"))
	latestPrompt := &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self}
	otherPrompt := &tgbotapi.Message{MessageID: 9000, From: &bot.Self, Text: "请输入邀请码价格"}
	for _, reply := range []*tgbotapi.Message{nil, oldPrompt, otherPrompt} {
		msg := groupReplyAdminMessage("17")
		msg.ReplyToMessage = reply
		handleInteractiveMessage(bot, msg)
		if price, err := books.BookRequestPrice(storage.DB); err != nil || price != 0 {
			t.Fatalf("unrelated reply saved price %d (%v)", price, err)
		}
	}
	cancelOld := groupReplyAdminMessage("取消")
	cancelOld.ReplyToMessage = oldPrompt
	handleInteractiveMessage(bot, cancelOld)
	if session := telegram.FindSession(1); session == nil || session.GetStep() != bookRequestPriceInputStep {
		t.Fatal("cancelling a stale prompt cancelled the latest price prompt")
	}
	msg := groupReplyAdminMessage("17")
	msg.ReplyToMessage = latestPrompt
	invalid := groupReplyAdminMessage("输入错误，请返回修改")
	invalid.ReplyToMessage = latestPrompt
	handleInteractiveMessage(bot, invalid)
	if session := telegram.FindSession(1); session == nil || session.GetStep() != bookRequestPriceInputStep {
		t.Fatal("invalid reply closed the price prompt")
	}
	if got := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(got, "请输入非负整数") {
		t.Fatalf("expected a price validation message, got %q", got)
	}
	handleInteractiveMessage(bot, msg)
	if price, err := books.BookRequestPrice(storage.DB); err != nil || price != 17 {
		t.Fatalf("latest prompt saved price %d (%v), want 17", price, err)
	}
	session := telegram.GetSession(1)
	session.SetStep("WAITING_MARKET_NAME")
	msg.Text = "21"
	msg.ReplyToMessage = oldPrompt
	handleInteractiveMessage(bot, msg)
	if session.GetStep() != "WAITING_MARKET_NAME" || session.GetTemp("market_name") != "" {
		t.Fatal("an expired price reply modified a different draft")
	}
}

func TestStaleBookConfirmationDoesNotModifyAnotherPrivateDraft(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	if err := storage.DB.AutoMigrate(&model.BookRequest{}, &model.BookRequestLog{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 1).Update("abs_user_id", "reader-1").Error; err != nil {
		t.Fatal(err)
	}
	handleInteractiveMessage(bot, groupReplyAdminMessage("求书"))
	handleInteractiveMessage(bot, groupReplyAdminMessage("https://www.ximalaya.com/album/123456"))
	prompt := &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self, Text: (*requests)[len(*requests)-1].fields["text"]}
	if !books.IsBookRequestConfirmationMessage(prompt.Text) {
		t.Fatalf("expected a book confirmation prompt, got %q", prompt.Text)
	}
	handleInteractiveMessage(bot, groupReplyAdminMessage("重新填写"))
	msg := groupReplyAdminMessage("取消")
	msg.ReplyToMessage = prompt
	handleInteractiveMessage(bot, msg)
	if session := telegram.FindSession(1); session == nil || session.GetStep() != "WAITING_BOOK_LINK" {
		t.Fatal("cancellation of an old confirmation closed the link entry step")
	}
	telegram.ClearSession(1)
	draft := telegram.GetSession(1)
	draft.SetStep("WAITING_MARKET_NAME")
	msg.Text = "确认提交"
	handleInteractiveMessage(bot, msg)
	if telegram.FindSession(1) != draft || draft.GetStep() != "WAITING_MARKET_NAME" || draft.GetTemp("market_name") != "" {
		t.Fatal("a reply to an old book confirmation changed the marketplace draft")
	}
}

func TestCancellingBookRequestPricePreservesSpiritFireConfirmation(t *testing.T) {
	bot, _ := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	quote := model.SpiritFireQuote{ID: "pending-fire-quote", UserID: 1, Action: "seek", ExpiresAt: time.Now().Add(time.Hour)}
	if err := storage.DB.Create(&quote).Error; err != nil {
		t.Fatal(err)
	}
	handleInteractiveMessage(bot, groupReplyAdminMessage("求书价格"))
	handleInteractiveMessage(bot, groupReplyAdminMessage("取消"))
	if telegram.FindSession(1) != nil {
		t.Fatal("cancelling did not clear book pricing session")
	}
	if err := storage.DB.First(&quote).Error; err != nil {
		t.Fatalf("cancelling book pricing affected spirit fire confirmation: %v", err)
	}
}

func TestBookSubmissionRechecksAccountEligibilityBeforeCharging(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	if err := storage.DB.AutoMigrate(&model.BookRequest{}, &model.BookRequestLog{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 2).Update("abs_user_id", "reader-2").Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.SetSystemConfigStringChecked(books.BookRequestPriceKey, "17"); err != nil {
		t.Fatal(err)
	}
	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 2}, Chat: &tgbotapi.Chat{ID: 2, Type: "private"}, Text: "求书"}
	handleInteractiveMessage(bot, msg)
	msg.Text = "https://www.ximalaya.com/album/123456"
	handleInteractiveMessage(bot, msg)
	suspended := false
	if err := storage.DB.Callback().Query().After("gorm:query").Register("test:suspend_after_book_preflight", func(tx *gorm.DB) {
		if suspended || tx.Statement.Table != "listening_abuse_records" {
			return
		}
		suspended = true
		if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 2).Update("admin_suspended", true).Error; err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	msg.Text = "确认提交"
	msg.ReplyToMessage = &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self}
	handleInteractiveMessage(bot, msg)
	if count := treasureTestCount(t, &model.BookRequest{}); !suspended || count != 0 || treasureTestBalance(t, 2) != 100 {
		t.Fatal("a suspension after preflight did not prevent submission and charging")
	}
	if got := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(got, "仅限当前有效的 ABS 用户") {
		t.Fatalf("expected an eligibility message, got %q", got)
	}
}

func TestRefilledBookRequestRejectsConfirmationForOldQuote(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	if err := storage.DB.AutoMigrate(&model.BookRequest{}, &model.BookRequestLog{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 2).Update("abs_user_id", "reader-2").Error; err != nil {
		t.Fatal(err)
	}
	send := func(userID int64, text string, replyTo *tgbotapi.Message) {
		handleInteractiveMessage(bot, &tgbotapi.Message{
			From: &tgbotapi.User{ID: userID}, Chat: &tgbotapi.Chat{ID: userID, Type: "private"},
			Text: text, ReplyToMessage: replyTo,
		})
	}
	const link = "https://www.ximalaya.com/album/123456"
	send(2, "求书", nil)
	send(2, link, nil)
	oldQuote := &tgbotapi.Message{MessageID: len(*requests), Text: (*requests)[len(*requests)-1].fields["text"]}
	if !strings.Contains(oldQuote.Text, "本次求书：免费") {
		t.Fatalf("expected a free quote, got %q", oldQuote.Text)
	}
	send(1, "求书价格", nil)
	send(1, "17", &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self})
	send(2, "重新填写", nil)
	send(2, link, nil)
	newQuote := &tgbotapi.Message{MessageID: len(*requests), Text: (*requests)[len(*requests)-1].fields["text"]}
	if !strings.Contains(newQuote.Text, "本次求书：17 积分") || !strings.Contains(newQuote.Text, "确认提交 17") {
		t.Fatalf("expected a new price and confirmation command, got %q", newQuote.Text)
	}
	send(2, "确认提交", oldQuote)
	send(2, "确认提交", nil)
	send(2, "确认提交 17", oldQuote)
	send(2, "确认提交 17", nil)
	send(2, "重新填写", oldQuote)
	send(2, "取消", oldQuote)
	if count := treasureTestCount(t, &model.BookRequest{}); count != 0 || treasureTestBalance(t, 2) != 100 {
		t.Fatal("confirmation for an old quote submitted or charged the request")
	}
	send(2, "确认提交 17", newQuote)
	if count := treasureTestCount(t, &model.BookRequest{}); count != 1 || treasureTestBalance(t, 2) != 83 {
		t.Fatal("confirmation for the latest quote did not submit a request and charge 17 points")
	}

	pending := model.BookRequest{UserID: 2, Status: books.BookRequestStatusNeedInfo, UserNote: "原说明", LastActionAt: time.Now()}
	if err := storage.DB.Create(&pending).Error; err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"确认提交 17", "确认提交", "重新填写"} {
		send(2, command, newQuote)
		if err := storage.DB.First(&pending, pending.ID).Error; err != nil {
			t.Fatal(err)
		}
		if pending.Status != books.BookRequestStatusNeedInfo || pending.UserNote != "原说明" {
			t.Fatalf("%q updated the unrelated request: status=%q, note=%q", command, pending.Status, pending.UserNote)
		}
	}
	if count := treasureTestCount(t, &model.BookRequest{}); count != 2 || treasureTestBalance(t, 2) != 83 {
		t.Fatal("duplicate confirmation created or charged another request")
	}
}

func TestBookRequestMenuRestartRequiresReplyToNewQuote(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	if err := storage.DB.AutoMigrate(&model.BookRequest{}, &model.BookRequestLog{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 2).Update("abs_user_id", "reader-2").Error; err != nil {
		t.Fatal(err)
	}
	open := func() *tgbotapi.Message {
		cb := groupReplyAdminCallback("unused")
		cb.From.ID, cb.Message.Chat.ID, cb.Data = 2, 2, "menu:cmd:book_new"
		if !handleMenuCallback(bot, cb) {
			t.Fatal("book menu command was not handled")
		}
		handleInteractiveMessage(bot, &tgbotapi.Message{
			From: cb.From, Chat: cb.Message.Chat, Text: "https://www.ximalaya.com/album/123456",
		})
		return &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self, Text: (*requests)[len(*requests)-1].fields["text"]}
	}
	oldQuote := open()
	if !strings.Contains(oldQuote.Text, "本次求书：免费") {
		t.Fatalf("expected a free quote, got %q", oldQuote.Text)
	}
	if err := storage.SetSystemConfigStringChecked(books.BookRequestPriceKey, "17"); err != nil {
		t.Fatal(err)
	}
	newQuote := open()
	if !strings.Contains(newQuote.Text, "本次求书：17 积分") {
		t.Fatalf("expected a 17-point quote, got %q", newQuote.Text)
	}
	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 2}, Chat: &tgbotapi.Chat{ID: 2, Type: "private"}, Text: "确认提交"}
	for _, reply := range []*tgbotapi.Message{nil, oldQuote, newQuote} {
		msg.ReplyToMessage = reply
		handleInteractiveMessage(bot, msg)
		wantCount, wantPoints := int64(0), 100
		if reply == newQuote {
			wantCount, wantPoints = 1, 83
		}
		if count, points := treasureTestCount(t, &model.BookRequest{}), treasureTestBalance(t, 2); count != wantCount || points != wantPoints {
			t.Fatalf("reply to %+v produced %d requests and %d points, want %d requests and %d points", reply, count, points, wantCount, wantPoints)
		}
	}
}

func TestBookRequestUnifiedPriceAndReconfirmation(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	if err := storage.DB.AutoMigrate(&model.BookRequest{}, &model.BookRequestLog{}); err != nil {
		t.Fatal(err)
	}
	expiresAt := time.Now().AddDate(0, 0, 30)
	for _, id := range []int64{2, 3, 4, 5} {
		t.Cleanup(func() { telegram.ClearSession(id) })
		if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", id).Updates(map[string]any{
			"abs_user_id": fmt.Sprintf("abs%d", id), "expire_at": expiresAt, "is_whitelist": id == 3,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	send := func(id int64, text string, reply *tgbotapi.Message) {
		handleInteractiveMessage(bot, &tgbotapi.Message{
			From: &tgbotapi.User{ID: id}, Chat: &tgbotapi.Chat{ID: id, Type: "private"}, Text: text, ReplyToMessage: reply,
		})
	}
	preview := func(id int64) *tgbotapi.Message {
		send(id, "求书", nil)
		send(id, "https://www.ximalaya.com/album/123456", nil)
		return &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self, Text: (*requests)[len(*requests)-1].fields["text"]}
	}
	assertSubmission := func(id int64, price int) {
		t.Helper()
		var req model.BookRequest
		if err := storage.DB.Where("user_id = ?", id).First(&req).Error; err != nil || req.CostPaid != price {
			t.Fatalf("user %d, expected a request priced at %d, got %d (%v)", id, price, req.CostPaid, err)
		}
		if balance := treasureTestBalance(t, id); balance != 100-price {
			t.Fatalf("user %d balance = %d, want %d", id, balance, 100-price)
		}
	}
	freeQuote := preview(2)
	if got := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(got, "本次求书：免费") {
		t.Fatalf("default confirmation should show free: %q", got)
	}
	send(2, "确认提交", freeQuote)
	assertSubmission(2, 0)
	oldQuote := preview(3)

	send(5, "求书价格", nil)
	send(5, "17", nil)
	if price, err := books.BookRequestPrice(storage.DB); err != nil || price != 0 {
		t.Fatalf("unauthorized price change: %d (%v)", price, err)
	}
	cb := groupReplyAdminCallback("ignored")
	cb.Data = "admin:cmd:book_price"
	if !handleAdminMenuCallback(bot, cb) {
		t.Fatal("admin menu did not handle the price button")
	}
	before := len(*requests)
	handleInteractiveMessage(bot, &tgbotapi.Message{
		From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: -100123, Type: "supergroup"}, Text: "17",
	})
	if len(*requests) != before || telegram.GetSession(1).GetStep() != bookRequestPriceInputStep {
		t.Fatal("pending private price input intercepted ordinary group text")
	}
	priceReply := groupReplyAdminMessage("17")
	priceReply.ReplyToMessage = &tgbotapi.Message{MessageID: before, From: &bot.Self}
	handleInteractiveMessage(bot, priceReply)
	client := bot.Client
	failed := false
	bot.Client = &http.Client{Transport: messageObserverTransport(func(req *http.Request) (*http.Response, error) {
		if !failed {
			failed = true
			return nil, errors.New("Telegram quote delivery unavailable")
		}
		return client.Do(req)
	})}
	send(3, "确认提交", oldQuote)
	bot.Client = client
	if !failed || telegram.GetSession(3).GetTemp("book_quoted_price") != "0" {
		t.Fatal("failed quote delivery replaced the displayed price")
	}
	send(3, "确认提交", oldQuote)
	if got := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(got, "本次求书：17 积分") || !strings.Contains(got, "确认提交 17") {
		t.Fatalf("updated confirmation should show new price and command: %q", got)
	}
	updatedQuote := &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self}
	send(3, "确认提交", oldQuote)
	if count := treasureTestCount(t, &model.BookRequest{}); count != 1 || treasureTestBalance(t, 3) != 100 {
		t.Fatal("repeat of the old confirmation created a request or charged the user")
	}
	send(3, "确认提交 17", updatedQuote)
	assertSubmission(3, 17)
	send(4, "确认提交", preview(4))
	assertSubmission(4, 17)
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 5).Update("points", 0).Error; err != nil {
		t.Fatal(err)
	}
	send(5, "确认提交", preview(5))
	if got := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(got, "积分不足") {
		t.Fatalf("paid submission should report insufficient points: %q", got)
	}
	if count := treasureTestCount(t, &model.BookRequest{}); count != 3 {
		t.Fatalf("insufficient points left a request, got %d total", count)
	}
}

func TestPendingBookReplyDoesNotConsumeMenusAndCommands(t *testing.T) {
	setupTreasureTestDB(t)
	previous := joinVerification
	joinVerification = nil
	t.Cleanup(func() { joinVerification = previous; telegram.ClearSession(1) })
	telegram.ClearSession(1)
	if err := storage.DB.AutoMigrate(&model.BookRequest{}, &model.BookRequestLog{}); err != nil {
		t.Fatal(err)
	}
	request := model.BookRequest{UserID: 1, Status: books.BookRequestStatusNeedInfo, UserNote: "原说明", LastActionAt: time.Now()}
	if err := storage.DB.Create(&request).Error; err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":1,"type":"private"}}}`)
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}}
	for _, command := range []string{"📋 我的档案", "📆 每日修行", "📿 斗气", "🏯 宗门", "🎮 活动", "📚 求书中心", "🧾 资产交易", "⚙️ 账号服务", "天道奖池"} {
		msg.Text = command
		handleInteractiveMessage(bot, msg)
		if err := storage.DB.First(&request, request.ID).Error; err != nil {
			t.Fatal(err)
		}
		if request.Status != books.BookRequestStatusNeedInfo || request.UserNote != "原说明" {
			t.Fatalf("command %q was consumed as a book-request reply: %+v", command, request)
		}
	}
	msg.Text = "补充专辑的完整名称"
	handleInteractiveMessage(bot, msg)
	if err := storage.DB.First(&request, request.ID).Error; err != nil {
		t.Fatal(err)
	}
	if request.Status != "claimed" || !strings.Contains(request.UserNote, msg.Text) {
		t.Fatalf("ordinary reply was not saved: %+v", request)
	}
}
