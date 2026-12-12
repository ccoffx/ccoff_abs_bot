package game

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestSpiritFireBoardsAndHornUseDisplayNames(t *testing.T) {
	setupGuardTestDB(t)
	if err := storage.DB.AutoMigrate(spiritfire.Models()...); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := spiritfire.Initialize(storage.DB, now); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = 1").Updates(map[string]any{"username": "ghost_tg_1", "display_name": "真实道友"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.SpiritFire{}).Where("id = 19").Updates(map[string]any{"owner_id": 1, "acquired_at": now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.SpiritFire{}).Where("id = 4").Updates(map[string]any{"owner_id": 1, "acquired_at": now, "listing_id": 42}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.SpiritFire{}).Where("id = 23").Update("owner_id", 987654321).Error; err != nil {
		t.Fatal(err)
	}
	const ownerLink = `<a href="tg://user?id=1">真实道友</a>`
	const missingOwnerLink = `<a href="tg://user?id=987654321">道友</a>`
	for _, holders := range []bool{false, true} {
		text, err := spiritFireBoard(holders, now)
		if err != nil || strings.Contains(text, "ghost") || strings.Contains(text, "（1）｜") {
			t.Fatalf("holders=%v text=%q err=%v", holders, text, err)
		}
		if holders {
			if !strings.Contains(text, ownerLink+"｜2种") || !strings.Contains(text, missingOwnerLink+"｜1种") {
				t.Fatalf("unexpected holder board: %q", text)
			}
			continue
		}
		owned, unowned, found := strings.Cut(text, "\n\n未认主（19）\n")
		if !found || !strings.Contains(owned, "\n已认主（3）\n#4 ") || !strings.Contains(owned, "｜"+ownerLink+"｜交易中 #42\n#19 ") || !strings.HasSuffix(owned, "｜"+missingOwnerLink) {
			t.Fatalf("unexpected owned section: %q", text)
		}
		if !strings.HasPrefix(unowned, "#2 ") || strings.Contains(unowned, "\n#23 ") ||
			strings.Contains(unowned, "\n#19 ") || !strings.HasSuffix(unowned, "\n\n#1 帝炎｜特殊｜暂未开放") {
			t.Fatalf("unexpected unowned section: %q", unowned)
		}
	}
	const nickname = "异火  <主人>&"
	const nicknameLink = `<a href="tg://user?id=1">异火  &lt;主人&gt;&amp;</a>`
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = 1").Update("nickname", nickname).Error; err != nil {
		t.Fatal(err)
	}
	bot, requests := secretRealmQueryRequests(t)
	for _, chat := range []tgbotapi.Chat{{ID: 1, Type: "private"}, {ID: -100, Type: "supergroup"}} {
		for _, command := range []string{"异火榜", "异火持有榜"} {
			msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &chat}
			before := len(requests())
			if !HandleSpiritFireCommand(bot, msg, command) {
				t.Fatalf("command not handled: %s", command)
			}
			sent := requests()[before:]
			if len(sent) != 1 || sent[0].Get("chat_id") != strconv.FormatInt(chat.ID, 10) ||
				sent[0].Get("parse_mode") != "HTML" || !strings.Contains(sent[0].Get("text"), nicknameLink) ||
				strings.Contains(sent[0].Get("text"), "真实道友") {
				t.Fatalf("chat=%s command=%s requests=%v", chat.Type, command, sent)
			}
		}
	}
	recipients, err := querySectHornRecipientsTx(storage.DB, sectHornScopeWorld, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recipients) == 0 || recipients[0].UserID != 1 || recipients[0].UserName != nickname {
		t.Fatal("horn did not load nickname", recipients)
	}
}
