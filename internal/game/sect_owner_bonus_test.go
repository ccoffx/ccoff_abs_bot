package game

import (
	"math"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/sectbonus"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestOwnerBonusAddsCultivationWithoutContributionOrCompounding(t *testing.T) {
	db, now, stat := setupListeningContributionTest(t)
	// Schedule before the historical day to exercise late refreshes as well.
	day, err := time.ParseInLocation("2006-01-02", stat.DayKey, time.FixedZone("CST", 8*3600))
	contributionMust(t, err)
	contributionMust(t, db.Model(&model.SpiritFireState{}).Where("id = ?", 1).Update("bonus_balance_day", stat.DayKey).Error)
	contributionMust(t, db.Create(&model.SpiritFireRules{EffectiveDay: stat.DayKey, JSON: spiritfire.Encode(spiritfire.DefaultRules())}).Error)
	contributionMust(t, sectbonus.Schedule(db, 1, true, day.Add(-time.Hour)))
	addContributionRetreat(t, db, stat.DayKey)
	const wantOwner, wantFire, wantBase = .192, 15.0528, 7.2
	assertListeningSync(t, now, wantBase+wantOwner+wantFire)
	assertContribution(t, db, 7)
	assertListeningSync(t, now, wantBase+wantOwner+wantFire)
	assertContribution(t, db, 7)
	var saved model.DailyListeningStat
	contributionMust(t, db.First(&saved, stat.ID).Error)
	if math.Abs(saved.SectOwnerBonusHours-wantOwner) > 1e-9 || math.Abs(saved.SpiritFireHours-wantFire) > 1e-9 ||
		saved.EffectiveHours != 6.4 || math.Abs(saved.BaseCultivationHours-wantBase) > 1e-9 {
		t.Fatalf("bonuses did not use the ordinary base independently: %+v", saved)
	}
	out := formatDailyListeningStat("今日净修为", saved, 10.24)
	if !strings.Contains(out, "宗主专享 +3%") || !strings.Contains(out, "+0.192") {
		t.Fatalf("owner bonus not visible: %s", out)
	}
}

func TestCreateAndTransferSectScheduleOwnerBonus(t *testing.T) {
	bot := setupSectRegressionTest(t)
	db := storage.DB
	contributionMust(t, db.AutoMigrate(&model.PointTransaction{}))
	contributionMust(t, db.Create(&model.User{TelegramID: 2, Points: 200}).Error)
	msg := &tgbotapi.Message{MessageID: 1, Chat: &tgbotapi.Chat{ID: 2, Type: "private"}, From: &tgbotapi.User{ID: 2, FirstName: "宗主"}}
	handleConfirmCreateSect(bot, msg, "新宗门")
	var sect model.Sect
	contributionMust(t, db.Where("owner_id = ?", 2).First(&sect).Error)
	var revision model.SectOwnerBonusRevision
	contributionMust(t, db.Where("user_id = ?", 2).First(&revision).Error)
	tomorrow := SectDayKey(time.Now().In(time.FixedZone("CST", 8*3600)).AddDate(0, 0, 1))
	if revision.DayKey != tomorrow || !revision.Enabled {
		t.Fatalf("creation did not schedule perk: %+v", revision)
	}
	contributionMust(t, db.Create(&model.SectMember{SectID: int64(sect.ID), UserID: 3, Role: sectRoleMember}).Error)
	handleTransferSectOwner(bot, msg, "3")
	contributionMust(t, db.Where("user_id = ?", 2).First(&revision).Error)
	if revision.Enabled {
		t.Fatal("old owner kept next-day bonus")
	}
	var next model.SectOwnerBonusRevision
	contributionMust(t, db.Where("user_id = ?", 3).First(&next).Error)
	if !next.Enabled || next.DayKey != tomorrow {
		t.Fatalf("new owner did not get next-day bonus: %+v", next)
	}
}

func TestDailyBonusBreakdownOmitsZeroAndMarkdown(t *testing.T) {
	stat := model.DailyListeningStat{BaseCultivationHours: 6.4}
	if got := DailyCultivationBreakdown(stat); got != "" {
		t.Fatal(got)
	}
	stat.SpiritFireHours = .8
	stat.SectOwnerBonusHours = .192
	if got := DailyCultivationBreakdown(stat); got != "\n  ├ 基础 6.400\n  └ 异火 +0.800、宗主 +0.192" {
		t.Fatal(got)
	}
	stat.SpiritFireHours = 0
	if got := DailyCultivationBreakdown(stat); strings.Contains(got, "异火") || !strings.Contains(got, "宗主 +0.192") {
		t.Fatal(got)
	}
}
