package game

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSpiritFireCultivationIntegrationAndHistoricalCorrection(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cultivation.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	old := storage.DB
	storage.DB = db
	t.Cleanup(func() { storage.DB = old; conn.Close() })
	for _, m := range append(append(spiritfire.Models(), &model.SectOwnerBonusRevision{}, &model.SectOwnerBonusState{}), &model.User{}, &model.DailyListeningStat{}, &model.SectCaveRetreat{}) {
		if err := db.AutoMigrate(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.User{TelegramID: 1, AbsUserID: "abs1"}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	launch := now.AddDate(0, 0, -2)
	if err := spiritfire.Initialize(db, launch); err != nil {
		t.Fatal(err)
	}
	ids := []uint{}
	for id := uint(2); id <= 23; id++ {
		ids = append(ids, id)
	}
	// Durable scheduled loadout was selected on the previous day.
	if err := db.Create(&model.SpiritFireLoadout{UserID: 1, EffectiveDay: SectDayKey(now), FireIDs: spiritfire.Encode(ids)}).Error; err != nil {
		t.Fatal(err)
	}
	records := []model.DailyListeningStat{
		{UserID: 1, AbsUserID: "abs1", DayKey: SectDayKey(launch.AddDate(0, 0, -1)), RawSeconds: 24 * 3600, CappedSeconds: 24 * 3600, EffectiveHours: 8.5},
		{UserID: 1, AbsUserID: "abs1", DayKey: SectDayKey(now), RawSeconds: 18 * 3600, CappedSeconds: 18 * 3600, EffectiveHours: 8.5},
	}
	if err := db.Create(&records).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, ok := totalCultivationEffectiveHoursFromDailyStats(1, now)
		if !ok || math.Abs(got-(8.5+28.492)) > 1e-9 {
			t.Fatalf("total %v ok=%v", got, ok)
		}
	}
	stat, ok, err := GetTodayDailyListeningStatChecked(1, now)
	if err != nil || !ok {
		t.Fatalf("today: %v %v", ok, err)
	}
	if stat.EffectiveHours != 8.5 || stat.BaseCultivationHours != 8.5 || math.Abs(stat.SpiritFireHours-19.992) > 1e-9 {
		t.Fatal(stat)
	}
	panel, err := spiritFirePanel(1, now)
	if err != nil || !strings.Contains(panel, "今日生效</b> · +235.2%") {
		t.Fatalf("panel does not show the effective fusion rate: %q, %v", panel, err)
	}
	// Sect activities still consume ordinary hours; fire does not inflate them.
	got, ok := GetTodaySectListeningHoursFromCache(1, now)
	if !ok || got != 8.5 {
		t.Fatalf("sect %v %v", got, ok)
	}
	// Another sample adds listening beyond the ordinary cultivation cap.
	if err := db.Model(&records[1]).Updates(map[string]any{"raw_seconds": 20 * 3600, "capped_seconds": 20 * 3600}).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, ok = totalCultivationEffectiveHoursFromDailyStats(1, now)
		if !ok || math.Abs(got-(8.5+28.492)) > 1e-9 {
			t.Fatalf("corrected total %v %v", got, ok)
		}
	}
	// Losing a snapshot table must fail instead of replacing cultivation with zero.
	if err := db.Exec("DROP TABLE spirit_fire_dailies").Error; err != nil {
		t.Fatal(err)
	}
	if _, ok := totalCultivationEffectiveHoursFromDailyStats(1, now); ok {
		t.Fatal("snapshot error ignored")
	}
}

func TestSpiritFireCutoverRepricesOnlyTodaysSettledCultivation(t *testing.T) {
	db, now, yesterday := setupListeningContributionTest(t)
	contributionMust(t, db.Model(&model.SpiritFireState{}).Where("id = ?", 1).Update("bonus_balance_day", "").Error)
	today := model.DailyListeningStat{UserID: 1, AbsUserID: "abs1", DayKey: SectDayKey(now),
		RawSeconds: 8 * 3600, CappedSeconds: 8 * 3600, EffectiveHours: 6.4}
	contributionMust(t, db.Create(&today).Error)
	assertListeningSync(t, now, 31.68)

	for i := 0; i < 2; i++ {
		contributionMust(t, InitializeSpiritFire(db, now))
		var gotYesterday, gotToday model.DailyListeningStat
		contributionMust(t, db.First(&gotYesterday, yesterday.ID).Error)
		contributionMust(t, db.First(&gotToday, today.ID).Error)
		if math.Abs(gotYesterday.SpiritFireHours-9.44) > 1e-9 || math.Abs(gotYesterday.AppliedTotalHours-15.84) > 1e-9 {
			t.Fatalf("historical cultivation changed: %+v", gotYesterday)
		}
		if math.Abs(gotToday.SpiritFireHours-15.0528) > 1e-9 || math.Abs(gotToday.AppliedTotalHours-21.4528) > 1e-9 {
			t.Fatalf("current day was not repriced and applied: %+v", gotToday)
		}
		var profile model.Cultivation
		contributionMust(t, db.First(&profile, "user_id = ?", 1).Error)
		if math.Abs(profile.TotalAudioTime-37.2928) > 1e-9 {
			t.Fatalf("profile was not adjusted exactly once: %+v", profile)
		}
	}
}

func TestFireCollectionSeparatesUsageFromMastery(t *testing.T) {
	setupGuardTestDB(t)
	db := storage.DB
	contributionMust(t, db.AutoMigrate(spiritfire.Models()...))
	now := time.Date(2026, 12, 30, 17, 0, 0, 0, spiritfire.Location)
	contributionMust(t, spiritfire.Initialize(db, now.AddDate(0, 0, -3)))
	contributionMust(t, db.Model(&model.SpiritFire{}).Where("id = ?", 5).Update("owner_id", 1).Error)
	contributionMust(t, spiritfire.SaveLoadout(db, 1, []uint{5}, now.AddDate(0, 0, -1)))
	check := func(at time.Time, button, today, tomorrow, mastery string) {
		t.Helper()
		text, keys, err := renderFireCard(1, "collection", 0, at)
		if err != nil || !strings.Contains(text, "先掌控，再启用") || len(keys.InlineKeyboard) == 0 || !strings.Contains(keys.InlineKeyboard[0][0].Text, button) {
			t.Fatalf("unexpected collection: %v %s %v", err, text, keys)
		}
		detail, _, err := renderFireCard(1, "own", 5, at)
		for _, want := range []string{"今日 · " + today, "明日 · " + tomorrow, " · " + mastery, "单火加成 +18%"} {
			if err != nil || !strings.Contains(detail, want) {
				t.Fatalf("missing %s: %v %s", want, err, detail)
			}
		}
	}
	contributionMust(t, db.Model(&model.SpiritFireState{}).Where("id = 1").Update("mastery_upgrade_day", "").Error)
	contributionMust(t, InitializeSpiritFire(db, now))
	check(now, "今日生效 · 已掌控", "单火启用", "单火启用", "已掌控")
	var count int64
	contributionMust(t, db.Model(&model.SpiritFireDaily{}).Count(&count).Error)
	if count != 0 {
		t.Fatal("viewing collection froze a snapshot")
	}
	snap, err := spiritfire.Snapshot(db, 1, spiritfire.Day(now))
	contributionMust(t, err)
	if snap.EffectivePercent() != 18 {
		t.Fatal(snap)
	}
	contributionMust(t, spiritfire.SaveLoadout(db, 1, []uint{}, now))
	check(now, "明日停用 · 已掌控", "单火启用", "未启用", "已掌控")

	next := now.AddDate(0, 0, 1)
	check(next, "未启用 · 已掌控", "未启用", "未启用", "已掌控")
	contributionMust(t, spiritfire.SaveLoadout(db, 1, []uint{5}, next))
	check(next, "明日启用 · 已掌控", "未启用", "单火启用", "已掌控")
}

func TestFireCardLocksUnmasteredAndPreviewsScheduledRates(t *testing.T) {
	setupGuardTestDB(t)
	db := storage.DB
	now := time.Date(2026, 12, 30, 17, 0, 0, 0, spiritfire.Location)
	contributionMust(t, db.AutoMigrate(spiritfire.Models()...))
	contributionMust(t, spiritfire.Initialize(db, now))
	contributionMust(t, db.Create(&model.User{TelegramID: 77, Username: "collector", Points: 200}).Error)
	contributionMust(t, db.Model(&model.SpiritFire{}).Where("id IN ?", []uint{5, 14}).Update("owner_id", 77).Error)
	contributionMust(t, db.Create(&model.SpiritFireMastery{UserID: 77, FireID: 5}).Error)
	contributionMust(t, spiritfire.SaveLoadout(db, 77, []uint{5}, now))
	rules := spiritfire.DefaultRules()
	rules.Percents[3] = 23
	contributionMust(t, db.Create(&model.SpiritFireRules{EffectiveDay: spiritfire.Tomorrow(now), JSON: spiritfire.Encode(rules)}).Error)
	detail, keys, err := renderFireCard(77, "own", 14, now)
	contributionMust(t, err)
	for _, want := range []string{"🔒 未掌控", "今日 +0% → 明日 +23%", "还差 1,300 积分、1 本古卷"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("missing %s: %s", want, detail)
		}
	}
	for _, row := range keys.InlineKeyboard {
		for _, key := range row {
			if key.CallbackData != nil && strings.Contains(*key.CallbackData, "equip:") {
				t.Fatalf("unmastered equip action %s", *key.CallbackData)
			}
		}
	}
}
