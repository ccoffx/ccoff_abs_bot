package app

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
)

func TestBatchCodeCashoutRoutesAndRollsBackStaleQuote(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	config.AppConfig.SecurityPepper = strings.Repeat("s", 64)
	if err := storage.DB.AutoMigrate(&model.InviteCode{}, &model.RenewCode{}, &model.MarketplaceListing{}, &model.MarketplaceSecret{}); err != nil {
		t.Fatal(err)
	}
	const invite, renew = "invite-batch-secret-123", "R30-renew-batch-secret-456"
	if err := storage.CreateInviteCodeRecord(storage.DB, invite); err != nil {
		t.Fatal(err)
	}
	if err := storage.CreateRenewCodeRecord(storage.DB, renew, 30); err != nil {
		t.Fatal(err)
	}

	handle := func(text string) {
		handleInteractiveMessage(bot, &tgbotapi.Message{From: &tgbotapi.User{ID: 2}, Chat: &tgbotapi.Chat{ID: 2, Type: "private"}, Text: text})
	}
	send := func(text string) string {
		t.Helper()
		before := len(*requests)
		handle(text)
		if len(*requests) == before {
			t.Fatalf("missing reply after input at step %s", telegram.GetSession(2).GetStep())
		}
		return (*requests)[len(*requests)-1].fields["text"]
	}
	checkState := func(cashedOut bool, points, entries int) {
		t.Helper()
		var inviteRecord model.InviteCode
		if err := storage.DB.First(&inviteRecord).Error; err != nil || inviteRecord.IsUsed != cashedOut || (inviteRecord.CashedOutAt != nil) != cashedOut {
			t.Fatalf("unexpected invite cashout state: %v, used=%v", err, inviteRecord.IsUsed)
		}
		var renewRecord model.RenewCode
		if err := storage.DB.First(&renewRecord).Error; err != nil || renewRecord.IsUsed != cashedOut || (renewRecord.CashedOutAt != nil) != cashedOut {
			t.Fatalf("unexpected renewal cashout state: %v, used=%v", err, renewRecord.IsUsed)
		}
		var user model.User
		if err := storage.DB.Where("telegram_id = ?", 2).First(&user).Error; err != nil || user.Points != points {
			t.Fatalf("wallet balance: %d, want %d, err=%v", user.Points, points, err)
		}
		var count int64
		if err := storage.DB.Model(&model.PointTransaction{}).Where("user_id = ? AND type = ?", 2, "code_cashout").Count(&count).Error; err != nil || count != int64(entries) {
			t.Fatalf("ledger entries: %d, want %d, err=%v", count, entries, err)
		}
	}

	if reply := send("卡密回收"); !strings.Contains(reply, "每行一张") {
		t.Fatalf("batch instructions missing: %s", reply)
	}
	if reply := send(invite + "\n " + invite); !strings.Contains(reply, "第 2 张卡密重复") {
		t.Fatalf("duplicate input was not rejected: %s", reply)
	}
	if reply := send(invite + "\nunknown-card"); !strings.Contains(reply, "第 2 张卡密无效") {
		t.Fatalf("invalid input was not rejected: %s", reply)
	}
	input := invite + "\r\n\r\n " + renew
	// A failed quote must keep the batch in the input step.
	{
		client := bot.Client
		failures := 0
		bot.Client = &http.Client{Transport: messageObserverTransport(func(req *http.Request) (*http.Response, error) {
			if failures == 0 {
				failures++
				return nil, errors.New("telegram quote delivery unavailable")
			}
			return client.Do(req)
		})}
		handle(input)
		bot.Client = client
		if failures != 1 {
			t.Fatalf("expected one rejected quote, got %d", failures)
		}
		handle("确认回收卡密")
		checkState(false, 100, 0)
	}
	if reply := send(invite + "\n返回"); !strings.Contains(reply, "第 2 张卡密无效") {
		t.Fatalf("pasted line was treated as navigation: %s", reply)
	}
	reply := send(input)
	for _, expected := range []string{"邀请码", "30 天续期卡", "合计：270 积分"} {
		if !strings.Contains(reply, expected) {
			t.Fatalf("quote missing %q: %s", expected, reply)
		}
	}
	if strings.Contains(reply, invite) || strings.Contains(reply, renew) {
		t.Fatal("quote exposed full card codes")
	}
	checkState(false, 100, 0)

	if err := storage.SetSystemConfigStringChecked("renew_price", "200"); err != nil {
		t.Fatal(err)
	}
	if reply := send("确认回收卡密"); !strings.Contains(reply, "第 2 张卡密的回收价已变化") {
		t.Fatalf("stale quote was not rejected: %s", reply)
	}
	checkState(false, 100, 0)

	send("回收卡密")
	if reply := send(input); !strings.Contains(reply, "合计：300 积分") {
		t.Fatalf("updated quote missing: %s", reply)
	}
	if reply := send("确认回收卡密"); !strings.Contains(reply, "已回收：2 张") || !strings.Contains(reply, "获得：300 积分") {
		t.Fatalf("batch cashout was not confirmed: %s", reply)
	}
	if step := telegram.GetSession(2).GetStep(); step != "IDLE" {
		t.Fatalf("completed quote remained in step %s", step)
	}
	checkState(true, 400, 2)
}
