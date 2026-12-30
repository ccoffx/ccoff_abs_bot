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
	if err := storage.DB.AutoMigrate(&model.RankTitleHolder{}, &model.Sect{}, &model.SectMember{}); err != nil {
		t.Fatal(err)
	}
	nickname, err := storage.NormalizeNickname(strings.Repeat("&"+strings.Repeat("\u0301", 20)+"🪐", 8))
	if err != nil {
		t.Fatal(err)
	}
	users := make([]model.User, wealthLeaderboardLimit+1)
	for index := range users {
		rank := index + 1
		users[index] = model.User{TelegramID: int64(rank + 100), Username: fmt.Sprintf("user_%d", rank), Nickname: nickname, Points: math.MaxInt - rank}
	}
	if err := storage.DB.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	tags := regexp.MustCompile(`<[^>]+>`)
	for page := 1; page <= 5; page++ {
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
			rank := start + index + 1
			prefix := fmt.Sprintf("<b>%d.</b>", rank)
			if rank <= 3 {
				prefix = []string{"🥇", "🥈", "🥉"}[rank-1]
			}
			if !strings.Contains(text, fmt.Sprintf(`%s <a href="tg://user?id=%d">`, prefix, user.TelegramID)) {
				t.Fatalf("page %d lost rank or identity link for %d", page, user.TelegramID)
			}
		}
		if !strings.Contains(text, fmt.Sprintf("第 %d/5 页", page)) || strings.Count(text, " 积分") != 10 {
			t.Fatalf("unexpected page %d: %s", page, text)
		}
		buttons := wealthLeaderboardPageMarkup(page, wealthLeaderboardTotalPages(total)).InlineKeyboard
		if len(buttons) != 1 || len(buttons[0]) != 5 {
			t.Fatalf("expected five direct page buttons: %v", buttons)
		}
		for i, button := range buttons[0] {
			if button.CallbackData == nil || *button.CallbackData != fmt.Sprintf("wealth_page:%d", i+1) || strings.Contains(button.Text, "·") != (page == i+1) {
				t.Fatalf("incorrect page button %d on page %d: %v", i+1, page, button)
			}
		}
	}
}

func TestWealthLeaderboardWalletNames(t *testing.T) {
	setupReferralAutoClaimTestDB(t)
	oldConfig := config.AppConfig
	config.AppConfig = nil
	t.Cleanup(func() { config.AppConfig = oldConfig })
	if err := storage.DB.AutoMigrate(&model.RankTitleHolder{}, &model.Sect{}, &model.SectMember{}); err != nil {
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
	text := formatWealthLeaderboardPage([]wealthLeaderboardEntry{
		{User: model.User{TelegramID: 101, Username: "login_a", Nickname: "星`舟_🪐", Points: 20}},
		{User: model.User{TelegramID: 202, Username: "login_b", Nickname: "星`舟_🪐", Points: 10}},
	}, 2, 1)
	if strings.Contains(text, "login") || !strings.Contains(text, `<a href="tg://user?id=101">星`+"`"+`舟_🪐</a>`) || !strings.Contains(text, `<a href="tg://user?id=202">星`+"`"+`舟_🪐</a>`) {
		t.Fatalf("unexpected personal labels: %s", text)
	}
}

func TestWealthLeaderboardShowsOnlyActiveSects(t *testing.T) {
	setupReferralAutoClaimTestDB(t)
	db := storage.DB
	if err := db.AutoMigrate(&model.RankTitleHolder{}, &model.Sect{}, &model.SectMember{}); err != nil {
		t.Fatal(err)
	}
	users := []model.User{
		{TelegramID: 101, Username: "one", Nickname: "萧炎", Points: 12580},
		{TelegramID: 102, Username: "two", Nickname: "萧薰儿", Points: 9970},
		{TelegramID: 103, Username: "three", Nickname: "小医仙", Points: 360},
		{TelegramID: 104, Username: "four", Nickname: "青鳞", Points: 200},
	}
	sect := model.Sect{Name: "炎<&>盟", OwnerID: 101}
	disbanded := model.Sect{Name: "旧宗门", OwnerID: 104}
	for _, row := range []any{&users, &sect, &disbanded} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	members := []model.SectMember{
		{UserID: 101, SectID: int64(sect.ID), Role: "owner"},
		{UserID: 102, SectID: int64(sect.ID)},
		{UserID: 103, SectID: int64(sect.ID)},
		{UserID: 104, SectID: int64(disbanded.ID), Role: "owner"},
	}
	if err := db.Create(&members).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&members[2]).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&disbanded).Error; err != nil {
		t.Fatal(err)
	}
	rows, total, page, err := loadWealthLeaderboardPage(5)
	if err != nil || total != 4 || len(rows) != 4 || page != 1 {
		t.Fatalf("rows=%v total=%d page=%d err=%v", rows, total, page, err)
	}
	text := formatWealthLeaderboardPage(rows, total, page)
	for _, want := range []string{
		"萧炎</a>【炎&lt;&amp;&gt;盟】 👑宗主\n　└ <b>12,580</b> 积分",
		"萧薰儿</a>【炎&lt;&amp;&gt;盟】\n　└ <b>9,970</b> 积分",
		"小医仙</a>【散修】\n　└ <b>360</b> 积分",
		"青鳞</a>【散修】\n　└ <b>200</b> 积分",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	if strings.Contains(text, "旧宗门") || strings.Contains(text, "第 1/1 页") || len(wealthLeaderboardPageMarkup(1, 1).InlineKeyboard) != 0 {
		t.Fatal("unexpected single page", text)
	}
}

func TestWealthLeaderboardKeepsWholeEmojiAndFullSectName(t *testing.T) {
	sect := "一二三四五六七八九十天地"
	name := strings.Repeat("👩🏽‍💻", 16)
	text := formatWealthLeaderboardPage([]wealthLeaderboardEntry{
		{User: model.User{TelegramID: 88, Nickname: name}, SectName: sect, IsSectOwner: true},
	}, 1, 1)
	if !strings.Contains(text, strings.Repeat("👩🏽‍💻", 6)+"…</a>【"+sect+"】 👑宗主") {
		t.Fatal(text)
	}
}
