package storage

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
)

func TestNormalizeNickname(t *testing.T) {
	for _, name := range []string{"小明_*`[ ]", "علي", "می‌روم", "क्\u200dष", "അവന്\u200d", "♥\ufe0e", "♥\ufe0f", "1\ufe0f\u20e3", "👩🏽‍💻", "🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f", strings.Repeat("👩‍👩‍👧‍👧", 16), strings.Repeat("e\u0301", 16)} {
		if got, err := NormalizeNickname("  " + name + "  "); got != name || err != nil {
			t.Errorf("NormalizeNickname(%q) = %q, %v", name, got, err)
		}
	}
	for _, name := range []string{" Star\u200c\u200d ", "Star\u200d\ufe0f", "Star\ufe0f", "Star \ufe0f"} {
		if got, err := NormalizeNickname(name); got != "Star" || err != nil {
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

func TestNicknameCountsDevanagariConjuncts(t *testing.T) {
	for _, count := range []int{9, 16} {
		name := strings.Repeat("क्ष", count)
		if got, err := NormalizeNickname(name); got != name || err != nil {
			t.Errorf("NormalizeNickname with %d conjuncts = %q, %v", count, got, err)
		}
	}
	if _, err := NormalizeNickname(strings.Repeat("क्ष", 17)); !errors.Is(err, ErrInvalidNickname) {
		t.Errorf("expected nickname with 17 conjuncts to be rejected, got %v", err)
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
	user.DisplayName = "Cafe\u0301"
	if _, err := NicknameQuote(user, "Café"); !errors.Is(err, ErrNicknameUnchanged) {
		t.Fatalf("equivalent Telegram default should be unchanged: %v", err)
	}
}

func TestNicknameQuotePreservesMeaningfulJoinersAndTags(t *testing.T) {
	for _, names := range [][2]string{
		{"👩🏽💻", "👩🏽‍💻"},
		{"میروم", "می‌روم"},
		{"അവന്", "അവന്\u200d"},
		{"♥\ufe0e", "♥\ufe0f"},
		{"⌚", "⌚\ufe0e"}, {"♥", "♥\ufe0f"},
		{"1", "1\u20e3"}, {"1\u20e3", "2\ufe0f\u20e3"}, {"1\u20e3", "1\ufe0e\u20e3"},
		{"0", "0\ufe00"}, {"\u3402", "\u3402\U000e0100"},
		{"\uf900", "\u8c48"}, {"\uf907", "\uf908"},
		{"🏴", "🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f"},
	} {
		name, err := NormalizeNickname(names[1])
		if name != names[1] || err != nil {
			t.Errorf("NormalizeNickname(%q) = %q, %v", names[1], name, err)
		}
		user := model.User{Nickname: names[0], NicknameChanged: true}
		if price, err := NicknameQuote(user, name); price != NicknameChangePrice || err != nil {
			t.Errorf("quote treated %q and %q as equivalent: price=%d err=%v", names[0], names[1], price, err)
		}
	}
}

func TestEquivalentNicknameVariantsDoNotCharge(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "canonical-nicknames.db")))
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
	for i, names := range [][2]string{
		{"Café", "Cafe\u0301"}, {"Cafe\u0301", "Café"},
		{"\uf900", "\u8c48\ufe00"}, {"\u8c48\ufe00", "\uf900"},
		{"\U0002f800", "\u4e3d\ufe00"}, {"\uf908", "\u9f9c\ufe01"},
		{"Star", "Star\u200d"}, {"Moon\u200d", "Moon"},
		{"അവന്\u200d", "അവൻ"}, {"അവൻ", "അവന്\u200d"},
		{"Star", "Star\ufe0f"}, {"Star", "S\ufe0etar"}, {"Star\ufe0f", "Star"},
		{"Star", "Star\ufe00"}, {"Star", "Star\U000e0100"}, {"\u3402", "\u3402\U000e01ef"},
		{"⌚", "⌚\ufe0f"}, {"⌚\ufe0f", "⌚"}, {"♥", "♥\ufe0e"},
		{"1\ufe0f\u20e3", "1\u20e3"}, {"1\u20e3", "1\ufe0f\u20e3"},
		{"第#\u20e3", "第#\ufe0f\u20e3"}, {"*\ufe0f\u20e3", "*\u20e3"},
		{"Star", "S\u200dtar"}, {"Star", "St\u200car"},
		{"Star", "Star\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f"},
		{"S\u200dtar\U000e0061", "Star"}, {"🏴", "🏴\U000e0061\U000e007f"},
	} {
		user := model.User{TelegramID: int64(i + 1), Username: "reader" + strconv.Itoa(i), Nickname: names[0], NicknameChanged: true, NicknameVersion: 1, Points: 20}
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := NicknameQuote(user, names[1]); !errors.Is(err, ErrNicknameUnchanged) {
			t.Fatalf("quote treated %q and %q as different: %v", names[0], names[1], err)
		}
		if err := ApplyNickname(db, user.TelegramID, user.ID, user.NicknameVersion, names[1], NicknameChangePrice); !errors.Is(err, ErrNicknameUnchanged) {
			t.Fatalf("confirmation treated equivalent names as a change: %v", err)
		}
		if err := db.First(&user, user.ID).Error; err != nil || user.Nickname != names[0] || user.NicknameVersion != 1 || user.Points != 20 {
			t.Fatalf("equivalent nickname changed the stored profile: %+v, %v", user, err)
		}
	}
	var charges int64
	if err := db.Model(&model.PointTransaction{}).Count(&charges).Error; err != nil || charges != 0 {
		t.Fatalf("equivalent nickname created a charge: %d, %v", charges, err)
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
	const legacyChillu = "അവന്\u200d"
	change(0, legacyChillu, 0, nil)
	if got := GroupNameIn(db, user.TelegramID, "旧快照"); got != legacyChillu {
		t.Fatalf("legacy chillu was changed when saved: %q", got)
	}
	change(0, "重放", 0, ErrNicknameStale)
	change(1, "അവൻ", 10, ErrNicknameUnchanged)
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
	if err := EnsureUserWalletFromSnapshotInTx(db, user.TelegramID, "报名时的旧称呼"); err != nil {
		t.Fatal(err)
	}
	if got := GroupNameIn(db, user.TelegramID, "旧快照"); got != "telegram_changed" {
		t.Fatalf("resolved %q after reset", got)
	}
	names := LoadGroupNames(db, []int64{user.TelegramID, 987654321}, func(id int64) int64 { return id })
	if got := names.Or(user.TelegramID, "旧快照"); got != "telegram_changed" {
		t.Fatalf("batch resolved %q after reset", got)
	}
	if got := names.Or(987654321, "987654321"); got != "道友" {
		t.Fatalf("batch exposed missing user's ID as a name: %q", got)
	}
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

func TestGroupNameAcceptsTelegramHandlesThatResemblePlaceholders(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "telegram-names.db")))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatal(err)
	}
	user := &tgbotapi.User{ID: 34567, FirstName: "Reader"}
	for _, handle := range []string{"tg_34567", "ghost_tg_fan", "ghost_tg_34567", "tg_34567"} {
		user.UserName = handle
		if _, _, err := EnsureUserWalletInTx(db, user); err != nil {
			t.Fatal(err)
		}
		if got := GroupNameFromTelegram(db, user.ID, "@"+handle, ""); got != "@"+handle {
			t.Errorf("fresh Telegram handle %q rendered as %q", handle, got)
		}
		if got := GroupNameIn(db, user.ID, ""); strings.TrimPrefix(got, "@") != handle {
			t.Errorf("cached Telegram handle %q rendered as %q", handle, got)
		}
	}
}
