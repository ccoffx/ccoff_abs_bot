package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func TestNicknamePrivatePreviewCancelAndReplay(t *testing.T) {
	setupTreasureTestDB(t)
	bot, replies, clearReplies := newCommandEntryTestBot(t)
	user := model.User{TelegramID: 509, Username: "login", AbsUserID: "abs", Points: 12}
	if err := storage.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { telegram.ClearSession(user.TelegramID) })
	from := &tgbotapi.User{ID: user.TelegramID}
	chat := &tgbotapi.Chat{ID: user.TelegramID, Type: "private"}
	message := &tgbotapi.Message{From: from, Chat: chat}
	click := func(action string, callbackChat *tgbotapi.Chat) {
		t.Helper()
		if !handleMenuCallback(bot, &tgbotapi.CallbackQuery{ID: "callback", From: from, Message: &tgbotapi.Message{Chat: callbackChat}, Data: nicknamePrefix + action}) {
			t.Fatalf("callback %s was not handled", action)
		}
	}
	preview := func(name, price string) string {
		t.Helper()
		clearReplies()
		click("edit", chat)
		message.Text = name
		handleInteractiveMessage(bot, message)
		session := telegram.GetSession(user.TelegramID)
		if session.GetStep() != nicknameConfirm || !strings.Contains(strings.Join(replies(), "\n"), "本次费用："+price+" 积分") {
			t.Fatalf("missing preview for %q: %v", name, replies())
		}
		return session.GetTemp("nickname_nonce")
	}
	check := func(name string, points int) {
		t.Helper()
		var saved model.User
		if err := storage.DB.First(&saved, user.ID).Error; err != nil || saved.Nickname != name || saved.Points != points {
			t.Fatalf("nickname=%q points=%d err=%v", saved.Nickname, saved.Points, err)
		}
	}
	first := preview("返回星海👩🏽‍💻", "0")
	click("ok:"+first, &tgbotapi.Chat{ID: -100, Type: "supergroup"})
	click("ok:"+first, &tgbotapi.Chat{ID: 510, Type: "private"})
	check("", 12)
	click("cancel:"+first, chat)
	click("ok:"+first, chat)
	check("", 12)
	second := preview("返回星海👩🏽‍💻", "0")
	click("ok:"+first, chat)
	check("", 12)
	click("ok:"+second, chat)
	check("返回星海👩🏽‍💻", 12)
	paid := preview("星河<旅人>", "10")
	if !strings.Contains(strings.Join(replies(), "\n"), "星河&lt;旅人&gt;") {
		t.Fatalf("nickname was not escaped in preview: %v", replies())
	}
	click("ok:"+paid, chat)
	click("ok:"+paid, chat)
	check("星河<旅人>", 2)

	round := model.TribulationRound{Status: activity.TribulationClosed}
	entries := []model.TribulationEntry{{UserID: user.TelegramID, UserName: "旧的 Telegram 称呼"}}
	text, _ := activity.RenderTribulationPanel(round, entries, time.Now())
	if !strings.Contains(text, fmt.Sprintf(`<a href="tg://user?id=%d">星河&lt;旅人&gt;</a>`, user.TelegramID)) || strings.Contains(text, entries[0].UserName) {
		t.Fatalf("new group panel did not use current nickname: %s", text)
	}
	clearReplies()
	click("reset", chat)
	if got := strings.Join(replies(), "\n"); !strings.Contains(got, "修改后："+textfmt.TelegramNameHTML(user.TelegramID, "道友")+"（默认）") || strings.Contains(got, user.Username) {
		t.Fatalf("reset preview did not use the default group label: %s", got)
	}
	reset := telegram.GetSession(user.TelegramID).GetTemp("nickname_nonce")
	click("ok:"+reset, chat)
	check("", 2)
	text, _ = activity.RenderTribulationPanel(round, entries, time.Now())
	if !strings.Contains(text, entries[0].UserName) || strings.Contains(text, "星河<旅人>") {
		t.Fatalf("new group panel did not restore its fallback: %s", text)
	}
}

func TestNicknameTextCancelPreservesPendingSpiritFireQuote(t *testing.T) {
	bot, _ := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	quote := model.SpiritFireQuote{ID: "nickname-cancel-quote", UserID: 1, Action: "seek", ExpiresAt: time.Now().Add(time.Minute)}
	if err := storage.DB.Create(&quote).Error; err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{nicknameInput, nicknameConfirm} {
		t.Run(step, func(t *testing.T) {
			telegram.GetSession(quote.UserID).SetStep(step)
			handleInteractiveMessage(bot, groupReplyAdminMessage("取消"))
			if telegram.FindSession(quote.UserID) != nil {
				t.Fatal("nickname session was not cleared")
			}
			var saved model.SpiritFireQuote
			if err := storage.DB.First(&saved, "id = ?", quote.ID).Error; err != nil || saved.Done {
				t.Fatalf("pending spirit fire quote changed: %+v, err=%v", saved, err)
			}
		})
	}
}

func TestNicknameEntryPreservesOtherPrivateSessions(t *testing.T) {
	bot, replies := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 1).Update("abs_user_id", "reader-1").Error; err != nil {
		t.Fatal(err)
	}
	msg := groupReplyAdminMessage(nicknameCommand)
	session := telegram.GetSession(msg.From.ID)
	session.SetStep("WAITING_BIND_USER")
	handleInteractiveMessage(bot, msg)
	if telegram.FindSession(msg.From.ID) != session || session.GetStep() != "WAITING_BIND_PASS" || session.GetTemp("username") != nicknameCommand {
		t.Fatal("nickname command text was not accepted as the binding username")
	}
	if last := (*replies)[len(*replies)-1].fields["text"]; !strings.Contains(last, "请输入密码验权") {
		t.Fatalf("expected the binding password prompt, got %s", last)
	}
	session.SetStep("GARDEN_SELL_PICKER")
	session.SetTemp("garden_sell_picker", "preserve picker")
	handleInteractiveMessage(bot, msg)
	if telegram.FindSession(msg.From.ID) != session || session.GetStep() != "GARDEN_SELL_PICKER" || session.GetTemp("garden_sell_picker") != "preserve picker" {
		t.Fatal("nickname command text cleared the garden sell picker")
	}
	session.SetStep("WAITING_BOOK_LINK")
	session.SetTemp("draft", "preserve me")
	handleInteractiveMessage(bot, msg)
	if last := (*replies)[len(*replies)-1].fields["text"]; !strings.Contains(last, "链接格式不正确") {
		t.Fatalf("expected the active book request to validate the input, got %s", last)
	}
	for _, action := range []string{"home", "edit", "reset"} {
		if !handleMenuCallback(bot, &tgbotapi.CallbackQuery{ID: "callback", From: msg.From, Message: msg, Data: nicknamePrefix + action}) {
			t.Fatalf("nickname callback %s was not handled", action)
		}
		if session := telegram.FindSession(msg.From.ID); session == nil || session.GetStep() != "WAITING_BOOK_LINK" || session.GetTemp("draft") != "preserve me" {
			t.Fatalf("nickname callback %s changed the book request", action)
		}
	}
	handleInteractiveMessage(bot, groupReplyAdminMessage("https://www.ximalaya.com/album/123456"))
	if session := telegram.FindSession(msg.From.ID); session == nil || session.GetStep() != "WAITING_BOOK_CONFIRM" {
		t.Fatal("book request did not continue to confirmation")
	}
	handleInteractiveMessage(bot, groupReplyAdminMessage("取消"))
	handleInteractiveMessage(bot, msg)
	if last := (*replies)[len(*replies)-1].fields["text"]; !strings.Contains(last, "首次设置免费") {
		t.Fatalf("idle nickname command did not open the panel: %s", last)
	}
}
