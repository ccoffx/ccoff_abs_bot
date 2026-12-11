package storage

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
)

func TestNormalizeNickname(t *testing.T) {
	for _, name := range []string{"小明_*`[ ]", "علي", "👩🏽‍💻", strings.Repeat("👩‍👩‍👧‍👧", 16), strings.Repeat("e\u0301", 16)} {
		if got, err := NormalizeNickname("  " + name + "  "); got != name || err != nil {
			t.Errorf("NormalizeNickname(%q) = %q, %v", name, got, err)
		}
	}
	for _, name := range []string{"", "　", "\n名字", "两\u2028行", "换\t行", "\u202e反序", "零\u200b宽", "\u200d", "\u2800", "\ufe0f", "\u0301", strings.Repeat("道", 17)} {
		if _, err := NormalizeNickname(name); !errors.Is(err, ErrInvalidNickname) {
			t.Errorf("invalid nickname %q accepted: %v", name, err)
		}
	}
	longName := strings.Repeat("a"+strings.Repeat("\u0301", 30), 16)
	if _, err := NormalizeNickname(longName); !errors.Is(err, ErrNicknameTooLong) {
		t.Fatalf("oversized nickname was not rejected: %v", err)
	}
}

func TestNicknameQuoteUsesGroupDefault(t *testing.T) {
	user := model.User{Username: "abs_login", AbsUserID: "abs_id"}
	if _, err := NicknameQuote(user, "道友"); !errors.Is(err, ErrNicknameUnchanged) {
		t.Fatalf("group default should be unchanged: %v", err)
	}
	if price, err := NicknameQuote(user, user.Username); price != 0 || err != nil {
		t.Fatalf("ABS login is not the group default: price=%d err=%v", price, err)
	}
}

func TestNicknameChargeAndResetAreAtomic(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "nicknames.db")))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.PointTransaction{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{TelegramID: 1, Username: "abs_login", AbsUserID: "abs_id", DisplayName: "telegram_default", Points: 15}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	change := func(version uint, name string, price int, want error) {
		t.Helper()
		if err := ApplyNickname(db, user.TelegramID, user.ID, version, name, price); !errors.Is(err, want) {
			t.Fatalf("change(%d, %q, %d): %v, want %v", version, name, price, err, want)
		}
	}
	change(0, "telegram_default", 0, ErrNicknameUnchanged)
	change(0, "初见", 0, nil)
	change(0, "重放", 0, ErrNicknameStale)
	change(1, "初见", 10, ErrNicknameUnchanged)
	if err := db.Exec(`CREATE TRIGGER reject_nickname_charge BEFORE INSERT ON point_transactions BEGIN SELECT RAISE(ABORT, 'ledger unavailable'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyNickname(db, user.TelegramID, user.ID, 1, "第二个昵称", 10); err == nil {
		t.Fatal("expected ledger failure")
	}
	if err := db.Exec("DROP TRIGGER reject_nickname_charge").Error; err != nil {
		t.Fatal(err)
	}
	change(1, "第二个昵称", 10, nil)
	change(1, "重复确认", 10, ErrNicknameStale)
	change(2, "另一个昵称", 10, ErrPointsNotEnough)
	if got := GroupNameIn(db, user.TelegramID, "旧快照"); got != "第二个昵称" {
		t.Fatalf("resolved %q after failed change", got)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		wallet, _, err := EnsureUserWalletInTx(tx, &tgbotapi.User{ID: user.TelegramID, UserName: "telegram_changed"})
		if err == nil && (wallet.DisplayName != "telegram_changed" || wallet.GroupDisplayLabel() != "第二个昵称") {
			t.Fatalf("unexpected wallet after refreshing Telegram name: %+v", wallet)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	change(2, "", 0, nil)
	change(3, "再改一次", 0, ErrNicknameStale)
	change(3, "再改一次", 10, ErrPointsNotEnough)
	var saved model.User
	if err := db.First(&saved, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Username != user.Username || saved.AbsUserID != user.AbsUserID || saved.Nickname != "" || !saved.NicknameChanged || saved.NicknameVersion != 3 || saved.Points != 5 || saved.GroupDisplayLabel() != "telegram_changed" {
		t.Fatalf("unexpected saved profile: %+v", saved)
	}
	var ledger []model.PointTransaction
	if err := db.Find(&ledger).Error; err != nil || len(ledger) != 1 || ledger[0].Type != "nickname_change" || ledger[0].Delta != -10 {
		t.Fatalf("incorrect ledger: %+v, err=%v", ledger, err)
	}
}
