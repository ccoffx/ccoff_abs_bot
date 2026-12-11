package game

import (
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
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
	for _, holders := range []bool{false, true} {
		text, err := spiritFireBoard(holders, now)
		if err != nil || strings.Contains(text, "ghost") || strings.Contains(text, "（1）｜") || strings.Contains(text, "987654321") {
			t.Fatalf("holders=%v text=%q err=%v", holders, text, err)
		}
		if holders {
			if !strings.Contains(text, "真实道友｜2种") || !strings.Contains(text, "道友｜1种") {
				t.Fatalf("unexpected holder board: %q", text)
			}
			continue
		}
		owned, unowned, found := strings.Cut(text, "\n\n未认主（19）\n")
		if !found || !strings.Contains(owned, "\n已认主（3）\n#4 ") || !strings.Contains(owned, "｜真实道友｜交易中 #42\n#19 ") || !strings.HasSuffix(owned, "｜道友") {
			t.Fatalf("unexpected owned section: %q", text)
		}
		if !strings.HasPrefix(unowned, "#2 ") || strings.Contains(unowned, "\n#23 ") ||
			strings.Contains(unowned, "\n#19 ") || !strings.HasSuffix(unowned, "\n\n#1 帝炎｜特殊｜暂未开放") {
			t.Fatalf("unexpected unowned section: %q", unowned)
		}
	}
	const nickname = "异火  主人"
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = 1").Update("nickname", nickname).Error; err != nil {
		t.Fatal(err)
	}
	for _, holders := range []bool{false, true} {
		text, err := spiritFireBoard(holders, now)
		if err != nil || !strings.Contains(text, nickname) || strings.Contains(text, "真实道友") {
			t.Fatalf("holders=%v text=%q err=%v", holders, text, err)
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
