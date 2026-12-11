package account

import (
	"fmt"
	"html"
	"math"
	"regexp"
	"strings"
	"testing"
	"unicode/utf16"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func TestWealthLeaderboardPagesFitWithLongValidNicknames(t *testing.T) {
	setupReferralAutoClaimTestDB(t)
	if err := storage.DB.AutoMigrate(&model.RankTitleHolder{}); err != nil {
		t.Fatal(err)
	}
	nickname, err := storage.NormalizeNickname(strings.Repeat("&"+strings.Repeat("\u0301", 20)+"🪐", 8))
	if err != nil {
		t.Fatal(err)
	}
	users := make([]model.User, wealthLeaderboardLimit)
	for index := range users {
		rank := index + 1
		users[index] = model.User{TelegramID: int64(rank + 100), Username: fmt.Sprintf("user_%d", rank), Nickname: nickname, Points: math.MaxInt - rank}
	}
	if err := storage.DB.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	tags := regexp.MustCompile(`<[^>]+>`)
	for page := 1; page <= 2; page++ {
		rows, total, actualPage, err := loadWealthLeaderboardPage(page)
		start := (page - 1) * wealthLeaderboardPageSize
		end := min(start+wealthLeaderboardPageSize, wealthLeaderboardLimit)
		if err != nil || total != wealthLeaderboardLimit || actualPage != page || len(rows) != end-start {
			t.Fatalf("page %d: rows=%d total=%d actualPage=%d err=%v", page, len(rows), total, actualPage, err)
		}
		text := formatWealthLeaderboardPage(rows, total, actualPage)
		visible := html.UnescapeString(tags.ReplaceAllString(text, ""))
		if length := len(utf16.Encode([]rune(visible))); length > 4096 {
			t.Fatalf("page %d exceeds Telegram message limit: %d UTF-16 units", page, length)
		}
		for index, user := range users[start:end] {
			if !strings.Contains(text, fmt.Sprintf(`第%d名 <a href="tg://user?id=%d">`, start+index+1, user.TelegramID)) {
				t.Fatalf("page %d lost rank or identity link for %d", page, user.TelegramID)
			}
		}
		if !strings.Contains(text, "每天点击") || !strings.Contains(text, fmt.Sprintf("页码：<code>%d/2</code>", page)) {
			t.Fatalf("page %d lost its page indicator or footer", page)
		}
	}
}

func TestWealthLeaderboardWalletNames(t *testing.T) {
	setupReferralAutoClaimTestDB(t)
	oldConfig := config.AppConfig
	config.AppConfig = nil
	t.Cleanup(func() { config.AppConfig = oldConfig })
	if err := storage.DB.AutoMigrate(&model.RankTitleHolder{}); err != nil {
		t.Fatal(err)
	}
	users := []model.User{
		{TelegramID: 1, Username: "ghost_tg_1", DisplayName: "小_明*", Points: 300},
		{TelegramID: 2, Username: "normal_account", Points: 200},
		{TelegramID: 3, Username: "ghost_tg_3", Points: 100},
		{TelegramID: 4, Username: "admin", Role: "admin", Points: 999},
	}
	if err := storage.DB.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	rows, total, page, err := loadWealthLeaderboardPage(1)
	if err != nil || total != 3 || page != 1 || len(rows) != 3 {
		t.Fatalf("load: rows=%v total=%d page=%d err=%v", rows, total, page, err)
	}
	text := formatWealthLeaderboardPage(rows, total, page)
	for _, want := range []string{textfmt.TelegramNameHTML(1, "小_明*"), textfmt.TelegramNameHTML(2, "道友"), textfmt.TelegramNameHTML(3, "道友")} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	if strings.Contains(text, "ghost") || strings.Contains(text, "normal_account") {
		t.Fatal("internal wallet name exposed", text)
	}
	for i, row := range rows {
		if row.TelegramID != int64(i+1) || row.Points != users[i].Points {
			t.Fatal("ranking or balance changed", rows)
		}
	}
	var saved model.User
	if err := storage.DB.First(&saved, users[0].ID).Error; err != nil || saved.Username != "ghost_tg_1" {
		t.Fatal("account identity changed", saved, err)
	}
}

func TestWealthLeaderboardLinksDuplicateNicknamesToTelegramUsers(t *testing.T) {
	text := formatWealthLeaderboardPage([]model.User{
		{TelegramID: 101, Username: "login_a", Nickname: "星`舟_🪐", Points: 20},
		{TelegramID: 202, Username: "login_b", Nickname: "星`舟_🪐", Points: 10},
	}, 2, 1)
	if strings.Contains(text, "login") || !strings.Contains(text, `<a href="tg://user?id=101">星`+"`"+`舟_🪐</a>`) || !strings.Contains(text, `<a href="tg://user?id=202">星`+"`"+`舟_🪐</a>`) {
		t.Fatalf("unexpected personal labels: %s", text)
	}
}
