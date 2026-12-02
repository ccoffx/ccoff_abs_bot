package app

import (
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestPrivateTextCancelInvalidatesPendingSpiritFireCards(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	deadline := time.Now().Add(time.Minute)
	receipt := spiritfire.Encode(spiritfire.SeekingResult{Count: 1, Points: 100, Fragments: 1})
	quotes := []model.SpiritFireQuote{
		{ID: "pending-draw", UserID: 1, Action: "seek", Quantity: 1, Points: 100, ExpiresAt: deadline},
		{ID: "pending-release", UserID: 1, Action: "release", ExpiresAt: deadline},
		{ID: "completed", UserID: 1, Action: "seek", Done: true, Quantity: 1, Points: 100, ResultJSON: receipt, ExpiresAt: deadline},
		{ID: "other-user", UserID: 2, Action: "seek", ExpiresAt: deadline},
		{ID: "admin-rules", UserID: 1, Action: "rules", ExpiresAt: deadline},
	}
	if err := storage.DB.Create(&quotes).Error; err != nil {
		t.Fatal(err)
	}
	telegram.ClearSession(1)
	msg := groupReplyAdminMessage("取消")
	handleInteractiveMessage(bot, msg)
	if last := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(last, "已取消待确认的异火操作") {
		t.Fatalf("missing cancellation notice: %s", last)
	}
	var remaining []string
	if err := storage.DB.Model(&model.SpiritFireQuote{}).Order("id").Pluck("id", &remaining).Error; err != nil || strings.Join(remaining, ",") != "admin-rules,completed,other-user" {
		t.Fatalf("unexpected remaining quotes: %v %v", remaining, err)
	}
	msg.MessageID = 99
	callback := &tgbotapi.CallbackQuery{ID: "stale-fire-card", From: msg.From, Message: msg, Data: "sf:confirm:pending-draw"}
	game.HandleSpiritFireCallback(bot, callback)
	if last := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(last, "确认单已取消或不可用") {
		t.Fatalf("stale card did not report cancellation: %s", last)
	}
	callback.Data = "sf:confirm:completed"
	game.HandleSpiritFireCallback(bot, callback)
	if last := (*requests)[len(*requests)-1].fields["text"]; !strings.Contains(last, "寻缘结果") {
		t.Fatalf("completed receipt was lost: %s", last)
	}
	var user model.User
	if err := storage.DB.Where("telegram_id = ?", 1).First(&user).Error; err != nil || user.Points != 100 {
		t.Fatalf("replaying either card changed points: %d %v", user.Points, err)
	}
}
