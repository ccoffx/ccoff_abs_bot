package game

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestCultivationRankShowsIncludedBonusesAndCurrentOwner(t *testing.T) {
	setupListeningAbuseScheduleDB(t)
	useCustomCultivationRealmTitle(t, 2, "斗师<进阶>&_试")
	db := storage.DB
	if err := db.AutoMigrate(&model.Cultivation{}, &model.Sect{}, &model.SectMember{}, &model.RankTitleHolder{}, &model.AutoDeleteMsg{}); err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 5; id++ {
		for _, row := range []any{
			&model.User{TelegramID: id, Username: fmt.Sprintf("login%d", id), DisplayName: fmt.Sprintf("rank%d", id), AbsUserID: fmt.Sprintf("abs%d", id)},
			&model.Cultivation{UserID: id, ListeningInitialized: true, MajorRealm: 2, MinorRealm: 1, TotalAudioTime: float64(100 - id), PillAudioTime: 10},
		} {
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, owner := range []int64{1, 4} {
		sect := model.Sect{Name: fmt.Sprintf("sect%d", owner), OwnerID: owner}
		if err := db.Create(&sect).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.SectMember{UserID: owner, SectID: int64(sect.ID), Role: "owner"}).Error; err != nil {
			t.Fatal(err)
		}
		if owner == 1 {
			if err := db.Create(&model.SectMember{UserID: 3, SectID: int64(sect.ID), Role: "member"}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	today := SectDayKey(time.Now())
	for _, row := range []model.DailyListeningStat{
		{UserID: 1, DayKey: today, SpiritFireHours: .85, SectOwnerBonusHours: .192},
		{UserID: 1, DayKey: "2020-01-01", SpiritFireHours: .4, SectOwnerBonusHours: .108},
		{UserID: 1, DayKey: "2099-01-01", SpiritFireHours: 999, SectOwnerBonusHours: 999},
		{UserID: 2, DayKey: today, SectOwnerBonusHours: .125},
		{UserID: 3, DayKey: today, SpiritFireHours: .0001},
	} {
		row.CultivationApplied = true
		row.AppliedEligible = true
		row.AppliedTotalHours = row.SpiritFireHours + row.SectOwnerBonusHours
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	deleted := model.DailyListeningStat{UserID: 1, DayKey: "2020-01-02", SpiritFireHours: 888, SectOwnerBonusHours: 888, CultivationApplied: true, AppliedEligible: true}
	if err := db.Create(&deleted).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&deleted).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DailyListeningStat{UserID: 5, DayKey: today, SpiritFireHours: 777, SectOwnerBonusHours: 777}).Error; err != nil {
		t.Fatal(err)
	}
	texts := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			texts <- r.Form.Get("text")
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":1,"type":"private"}}}`)
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	HandleCultivationRank(bot, 1)
	text := <-texts
	if strings.Count(text, "斗师&lt;进阶&gt;&amp;_试") != 5 {
		t.Fatal("custom realm titles are not HTML-escaped", text)
	}
	entries := strings.Split(text, "\n\n")
	if len(entries) != 7 {
		t.Fatal("incomplete ranking", text)
	}
	for i, expected := range []struct{ identity, bonus string }{
		{"【sect1】 👑宗主", "└ 苦修含异火 +1.250、宗主 +0.300"},
		{"【散修】", "└ 苦修含宗主 +0.125"},
		{"【sect1】", "└ 苦修含异火 &lt;0.001"},
		{"【sect4】 👑宗主", ""},
		{"【散修】", ""},
	} {
		lines := strings.Split(entries[i+1], "\n")
		name := fmt.Sprintf(`<a href="tg://user?id=%d">rank%d</a>`, i+1, i+1)
		if !strings.HasSuffix(lines[0], name+expected.identity) {
			t.Errorf("incorrect identity for rank %d: %s", i+1, lines[0])
		}
		if len(lines) < 3 || strings.TrimSpace(strings.Join(lines[3:], "\n")) != expected.bonus {
			t.Errorf("incorrect bonus for rank %d: %s", i+1, entries[i+1])
		}
	}
	if !strings.Contains(entries[1], "总修为 <code>109.0</code> 小时\n  苦修 99.0 · 药力 10.0") {
		t.Fatal("bonus should already be included in cultivation", entries[1])
	}
	if strings.Contains(text, "login") || strings.Contains(text, "创建宗门") || strings.Contains(text, "+3%") ||
		!strings.Contains(entries[6], "排名可能滞后") || !strings.Contains(entries[6], "<code>突破</code>") {
		t.Fatal("unexpected name or footer", text)
	}
}
