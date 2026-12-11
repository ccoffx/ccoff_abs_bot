package titles

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/realm"
	"ccoff-abs-bot/internal/storage"
)

func setupTitleTestDB(t *testing.T) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "titles.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	oldDB, oldConfig := storage.DB, config.AppConfig
	storage.DB = db
	config.AppConfig = &config.Config{NoticeGroupID: -100}
	t.Cleanup(func() { storage.DB = oldDB; config.AppConfig = oldConfig; _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.Cultivation{}, &model.CultivationRealmConfig{}, &model.CultivationMinorRealmConfig{}, &model.TitleGroup{}, &model.TitleMember{}, &model.TitleMemberSyncRequest{}, &model.RankTitleHolder{}, &model.RankTitleHistory{}, &model.Sect{}, &model.TitleEquipment{}, &model.TribulationTitleHolder{}, &model.TribulationTitleHistory{}, &model.TribulationTitleStat{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.DailyListeningStat{}, &model.WorldBossEvent{}, &model.WorldBossParticipant{}, &model.GardenPlanting{}, &model.GardenAlchemyRecord{}); err != nil {
		t.Fatal(err)
	}
	majors, minors := realm.Defaults(), realm.DefaultMinors()
	if err := storage.InitializeGardenProductionTotals(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&majors).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&minors).Error; err != nil {
		t.Fatal(err)
	}
	for _, u := range []model.User{{TelegramID: 1, Username: "account", AbsUserID: "abs1"}, {TelegramID: 2, Username: "second", AbsUserID: "abs2"}, {TelegramID: 3, Username: "wallet"}} {
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.Cultivation{UserID: 1, MajorRealm: 2, MinorRealm: 3}).Error; err != nil {
		t.Fatal(err)
	}
}

func titleTestEquipment(t *testing.T, chatID, userID int64) model.TitleEquipment {
	t.Helper()
	var e model.TitleEquipment
	if err := storage.DB.First(&e, "chat_id = ? AND user_id = ?", chatID, userID).Error; err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAccountRealmTitlesExistWithoutPlayingAndFollowRealm(t *testing.T) {
	setupTitleTestDB(t)
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	first := titleTestEquipment(t, -100, 1)
	if first.TitleKey != RealmKey || first.DesiredTag != "三星斗师" {
		t.Fatal("default is not current realm", first)
	}
	second := titleTestEquipment(t, -100, 2)
	if second.TitleKey != RealmKey || second.DesiredTag != "斗之气一段" {
		t.Fatal("new account has no initial title", second)
	}
	var n int64
	if err := storage.DB.Model(&model.TitleEquipment{}).Where("user_id = ?", 3).Count(&n).Error; err != nil || n != 0 {
		t.Fatal("wallet incorrectly awarded realm title", n, err)
	}
	if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{"major_realm": 9, "minor_realm": 10}).Error; err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	changed := titleTestEquipment(t, -100, 1)
	if changed.DesiredTag != "斗尊巅峰十转" || changed.Version != first.Version+1 {
		t.Fatal("realm change not queued", changed)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if unchanged := titleTestEquipment(t, -100, 1); unchanged.Version != changed.Version {
		t.Fatal("no-op refresh queued duplicate tag update")
	}
	out, markup, err := Render(-100, 1, false)
	if err != nil || !strings.Contains(out, "斗尊巅峰十转") || !strings.Contains(out, "境界称号") {
		t.Fatal("realm title missing from profile", out, err)
	}
	found := false
	for _, row := range markup.InlineKeyboard {
		for _, b := range row {
			if b.CallbackData != nil && *b.CallbackData == "titles:equip:-100:realm" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("realm title cannot be worn")
	}
	root, _, err := renderDefaultGroup(1, false)
	if err != nil || !strings.Contains(root, "境界称号") || !strings.Contains(root, "斗尊巅峰十转") {
		t.Fatal("default profile still depends on game participation", root, err)
	}
}

func TestRealmTitleEscapesHTMLBodyButNotButton(t *testing.T) {
	setupTitleTestDB(t)
	if err := storage.DB.Model(&model.CultivationRealmConfig{}).Where("major_realm = ?", 2).Update("title_name", "斗师<进阶>&_试").Error; err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	text, markup, err := Render(-100, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(text, "三星斗师&lt;进阶&gt;&amp;_试") != 2 || strings.Contains(text, "斗师<进阶>") {
		t.Fatal("realm title is not HTML-escaped in both profile fields", text)
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.Text == "佩戴 · 三星斗师<进阶>&_试" {
				return
			}
		}
	}
	t.Fatal("realm title button does not preserve the original text")
}

func TestOtherTitleSelectionPreservedThenFallsBackToLatestRealm(t *testing.T) {
	setupTitleTestDB(t)
	registerTestGroupTitle(t)
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.TribulationTitleHolder{ChatID: -100, TitleKey: "escape", UserID: 1, Count: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := Equip(-100, 1, "escape"); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{"major_realm": 10, "minor_realm": 4}).Error; err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if e := titleTestEquipment(t, -100, 1); e.TitleKey != "escape" || e.DesiredTag != "临阵脱身" {
		t.Fatal("realm refresh overwrote explicit title", e)
	}
	if err := Equip(-100, 1, ""); err != nil {
		t.Fatal(err)
	}
	if e := titleTestEquipment(t, -100, 1); e.TitleKey != RealmKey || e.DesiredTag != "巅峰半圣" {
		t.Fatal("reset did not select current realm", e)
	}
	if err := Equip(-100, 1, "escape"); err != nil {
		t.Fatal(err)
	}
	if err := Transaction(func(tx *gorm.DB) error { return FallbackInTx(tx, -100, 1, "escape") }); err != nil {
		t.Fatal(err)
	}
	if e := titleTestEquipment(t, -100, 1); e.TitleKey != RealmKey || e.DesiredTag != "巅峰半圣" {
		t.Fatal("lost title did not fall back", e)
	}
	if err := Equip(-100, 3, RealmKey); !errors.Is(err, ErrNotHeld) {
		t.Fatal("wallet wore unearned realm title", err)
	}
}

func TestUnbindingRemovesRealmTagAndRebindingRestoresDefault(t *testing.T) {
	setupTitleTestDB(t)
	if err := TrackMember(-100, "官方群", 1); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 1).Update("status", "unbound").Error; err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if e := titleTestEquipment(t, -100, 1); e.DesiredTag != "" {
		t.Fatal("unbound account kept realm tag", e)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 1).Update("status", "active").Error; err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if e := titleTestEquipment(t, -100, 1); e.DesiredTag != "三星斗师" {
		t.Fatal("rebinding did not restore realm", e)
	}
	// 数据库读取失败必须返回错误，不可按“没有账号”清空标签。
	if err := storage.DB.Migrator().DropTable(&model.CultivationMinorRealmConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err == nil {
		t.Fatal("configuration read error treated as no title")
	}
	if e := titleTestEquipment(t, -100, 1); e.DesiredTag != "三星斗师" {
		t.Fatal("failed refresh erased tag", e)
	}
}

func TestBindingAfterGroupActivityAddsDefaultWithoutAnotherMessage(t *testing.T) {
	setupTitleTestDB(t)
	if err := TrackMember(-100, "官方群", 3); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 3).Update("abs_user_id", "newly-bound").Error; err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if e := titleTestEquipment(t, -100, 3); e.TitleKey != RealmKey || e.DesiredTag != "斗之气一段" {
		t.Fatal("binding after group activity did not queue default", e)
	}
}

func TestGameTitleLeaderboardKeepsIncumbentFirstOnTiedCounts(t *testing.T) {
	setupTitleTestDB(t)
	registerTestGroupTitle(t)
	if err := TrackMember(-100, "测试群", 1); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// 两名原本并列的玩家在同局各增加一次，现任较晚入阵。
	// 归属应继续保留现任，不能因本次入阵顺序让榜单第一变人。
	createActivityTitleRows(t,
		&model.TribulationTitleStat{ChatID: -100, TitleKey: "escape", UserID: 1, UserName: "挑战者", Count: 5, LastAchievedAt: now, LastEntryID: 10},
		&model.TribulationTitleStat{ChatID: -100, TitleKey: "escape", UserID: 2, UserName: "现任道友", Count: 5, LastAchievedAt: now, LastEntryID: 11},
		&model.TribulationTitleHolder{ChatID: -100, TitleKey: "escape", UserID: 2, UserName: "现任道友", Count: 5, AcquiredAt: now.Add(-2 * time.Hour)})
	out, _, err := Render(-100, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "现任：<a href=\"tg://user?id=2\">现任道友</a> · 5 次\n1. <a href=\"tg://user?id=2\">现任道友</a> · 5 次\n2. <a href=\"tg://user?id=1\">挑战者</a> · 5 次") {
		t.Fatal("game title leaderboard disagrees with the tied incumbent", out)
	}
}

func TestRealmTitleIgnoresObsoleteStageNames(t *testing.T) {
	for _, tc := range []struct {
		major, minor int
		old, want    string
	}{
		{0, 2, "前期", "斗之气二段"},
		{2, 1, "初期", "一星斗师"},
		{2, 2, "中期", "二星斗师"},
		{2, 3, "后期", "三星斗师"},
		{2, 4, "圆满", "四星斗师"},
		{9, 4, "大圆满", "斗尊巅峰四转"},
		{10, 2, "中期", "中阶半圣"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			setupTitleTestDB(t)
			if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{"major_realm": tc.major, "minor_realm": tc.minor}).Error; err != nil {
				t.Fatal(err)
			}
			if err := storage.DB.Model(&model.CultivationMinorRealmConfig{}).Where("major_realm = ? AND minor_realm = ?", tc.major, tc.minor).Update("name", tc.old).Error; err != nil {
				t.Fatal(err)
			}
			if err := TrackMember(-100, "交流群", 1); err != nil {
				t.Fatal(err)
			}
			// 已入队的旧标签也应在默认称号巡检时更新。
			if err := storage.DB.Model(&model.TitleEquipment{}).Where("chat_id = ? AND user_id = ?", -100, 1).Update("desired_tag", tc.old).Error; err != nil {
				t.Fatal(err)
			}
			if err := RefreshDefaults(); err != nil {
				t.Fatal(err)
			}
			if e := titleTestEquipment(t, -100, 1); e.DesiredTag != tc.want {
				t.Fatalf("queued title = %q, want %q", e.DesiredTag, tc.want)
			}
			out, markup, err := renderDefaultGroup(1, false)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "当前境界："+tc.want) || !strings.Contains(out, "当前佩戴：📿 "+tc.want) || strings.Contains(out, tc.old) {
				t.Fatal("profile kept obsolete name", out)
			}
			found := false
			for _, row := range markup.InlineKeyboard {
				for _, b := range row {
					if b.Text == "佩戴 · "+tc.want {
						found = true
					}
				}
			}
			if !found {
				t.Fatal("equipment button has inconsistent stage name", markup)
			}
		})
	}
}

// 测试专属称号用于覆盖通用称号同步机制，线上不注册猜阵称号。
func registerTestGroupTitle(t *testing.T) {
	t.Helper()
	previous := UniqueDefinitions
	UniqueDefinitions = []Definition{{Key: "escape", Name: "临阵脱身", Source: "tribulation", Unique: true}}
	t.Cleanup(func() { UniqueDefinitions = previous })
}

func TestRetiredTribulationTitlesRejectEquipAndRestoreRealm(t *testing.T) {
	setupTitleTestDB(t)
	for _, key := range []string{"escape", "backfire", "steadfast", "lone"} {
		if _, ok := ByKey(key); ok {
			t.Fatalf("retired title still registered: %s", key)
		}
		if err := storage.DB.Create(&model.TribulationTitleHolder{ChatID: -100, UserID: 1, TitleKey: key, Count: 10}).Error; err != nil {
			t.Fatal(err)
		}
		if err := Equip(-100, 1, key); !errors.Is(err, ErrNotHeld) {
			t.Fatalf("old title button accepted: %s err=%v", key, err)
		}
		if err := Transaction(func(tx *gorm.DB) error {
			return setDesiredInTx(tx, -100, 1, key, "旧猜阵称号", true)
		}); err != nil {
			t.Fatal(err)
		}
		if err := RefreshDefaults(); err != nil {
			t.Fatal(err)
		}
		e := titleTestEquipment(t, -100, 1)
		if e.TitleKey != RealmKey || e.DesiredTag != "三星斗师" || e.NextSyncAt.After(time.Now()) {
			t.Fatalf("retired title did not queue realm fallback: %+v", e)
		}
	}
	out, markup, err := Render(-100, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "猜阵") || strings.Contains(out, "临阵脱身") {
		t.Fatal("retired titles shown", out)
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.CallbackData != nil && strings.HasSuffix(*button.CallbackData, ":escape") {
				t.Fatal("retired title offered for equip")
			}
		}
	}
}
