package game

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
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
		view, err := spiritFireBoard(holders, 1, now)
		text := view.text
		if err != nil || strings.Contains(text, "ghost") || !strings.Contains(text, ownerLink) || !strings.Contains(text, missingOwnerLink) {
			t.Fatalf("holders=%v text=%q err=%v", holders, text, err)
		}
		if holders {
			if !strings.Contains(text, "收藏 <b>2</b> 种") || !strings.Contains(text, "收藏 <b>1</b> 种") {
				t.Fatal(text)
			}
			continue
		}
		if !strings.Contains(text, "已认主 3 · 未认主 19") || !strings.Contains(text, ownerLink+" · 交易中 #42") || len(view.markup.InlineKeyboard) != 1 {
			t.Fatal(text)
		}
		for page := 2; page <= 3; page++ {
			next, err := spiritFireBoard(false, page, now)
			if err != nil || next.page != page {
				t.Fatal(err, next)
			}
			text += next.text
		}
		owned, unowned, found := strings.Cut(text, "<b>未认主</b>\n")
		if !found || !strings.Contains(owned, "#4 ") || !strings.Contains(owned, "#19 ") || !strings.Contains(owned, "#23 ") || !strings.HasPrefix(unowned, "#2 ") || strings.Contains(unowned, "#19 ") || strings.Contains(unowned, "#23 ") || !strings.HasSuffix(unowned, "#1 帝炎 · 暂未开放") {
			t.Fatal(text)
		}
		for id := 2; id <= 23; id++ {
			if strings.Count(text, fmt.Sprintf("#%d <b>", id)) != 1 {
				t.Fatalf("lost or repeated fire %d", id)
			}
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

func TestFireRankGroupPagination(t *testing.T) {
	setupGuardTestDB(t)
	contributionMust(t, storage.DB.AutoMigrate(spiritfire.Models()...))
	contributionMust(t, spiritfire.Initialize(storage.DB, time.Now()))
	contributionMust(t, storage.DB.Model(&model.SpiritFire{}).Where("rank > 1").Update("owner_id", gorm.Expr("id")).Error)
	bot, requests := secretRealmQueryRequests(t)
	for _, prefix := range []string{fireRankPrefix, fireHoldersPrefix} {
		cb := &tgbotapi.CallbackQuery{ID: "fire", Data: prefix + "3", From: &tgbotapi.User{ID: 1}, Message: &tgbotapi.Message{MessageID: 25, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}}}
		before := len(requests())
		if !HandleFireRankCallback(bot, cb) {
			t.Fatal("not handled")
		}
		got := requests()[before:]
		if len(got) != 2 || got[0].Get("message_id") != "25" || !strings.Contains(got[0].Get("text"), "第 3/3 页") || strings.Count(got[0].Get("text"), "tg://user?id=") != 2 {
			t.Fatal(got)
		}
		cb.Data = "sf:loadout"
		if HandleFireRankCallback(bot, cb) {
			t.Fatal("private action handled as board")
		}
	}
}
