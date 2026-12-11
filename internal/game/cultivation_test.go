package game

import (
	"errors"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/realm"
	"ccoff-abs-bot/internal/storage"
)

func useCustomCultivationRealmTitle(t *testing.T, major int, title string) {
	t.Helper()
	rules := buildDefaultCultivationRuleSet("test")
	realmConfig := rules.Realms[major]
	realmConfig.TitleName = title
	rules.Realms[major] = realmConfig
	if err := ValidateCultivationRuleSet(rules); err != nil {
		t.Fatal(err)
	}
	cultivationRuleCache.mu.Lock()
	previous := cultivationRuleCache.rules
	cultivationRuleCache.rules = rules
	cultivationRuleCache.mu.Unlock()
	t.Cleanup(func() {
		cultivationRuleCache.mu.Lock()
		cultivationRuleCache.rules = previous
		cultivationRuleCache.mu.Unlock()
	})
}

func TestDouQiRealmDefaultsAndFallbackDisplay(t *testing.T) {
	rules := buildDefaultCultivationRuleSet("test")
	if err := ValidateCultivationRuleSet(rules); err != nil {
		t.Fatal(err)
	}
	if len(rules.Realms) != 13 || len(rules.MinorRealms) != 13 || len(rules.Breakthroughs) != 12 {
		t.Fatal("realm or breakthrough counts changed")
	}
	cultivationRuleCache.mu.Lock()
	previous := cultivationRuleCache.rules
	cultivationRuleCache.rules = &CultivationRuleSet{}
	cultivationRuleCache.mu.Unlock()
	t.Cleanup(func() {
		cultivationRuleCache.mu.Lock()
		cultivationRuleCache.rules = previous
		cultivationRuleCache.mu.Unlock()
	})
	wantNames := []string{"斗之气九段", "九星斗者", "九星斗师", "九星大斗师", "九星斗灵", "九星斗王", "九星斗皇", "九星斗宗", "九星斗尊", "斗尊巅峰十转", "巅峰半圣", "九星斗圣", "斗帝"}
	for major, name := range wantNames {
		count := realm.StageCount(major)
		if got := GetRealmName(&model.Cultivation{MajorRealm: major, MinorRealm: count}); got != "【"+name+"】" {
			t.Fatalf("major %d fallback: %s", major, got)
		}
		if len(rules.MinorRealms[major]) != count {
			t.Fatalf("major %d lost stages", major)
		}
	}
	if got := GetRealmName(&model.Cultivation{MajorRealm: -1}); got != "【震古烁今大能】" {
		t.Fatalf("invalid realm: %q", got)
	}
}

func TestBreakthroughPoolFailureRollsBackThenRetrySettlesOnce(t *testing.T) {
	setupGuardTestDB(t)
	db := storage.DB
	req, ok := getBreakthroughSettingFromRules(1)
	if !ok {
		t.Fatal("missing breakthrough rule for 斗者")
	}
	contributionMust(t, db.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{"major_realm": 1, "minor_realm": 9}).Error)
	item := model.Inventory{UserID: 1, ItemName: req.PillName, Quantity: 1}
	contributionMust(t, db.Create(&item).Error)
	contributionMust(t, db.Create(&model.SystemConfig{Key: "fusion_pool_points", Value: "290"}).Error)
	contributionMust(t, db.Exec(`CREATE TRIGGER reject_breakthrough_pool_update
		BEFORE UPDATE OF value ON system_configs WHEN OLD.key = 'fusion_pool_points'
		BEGIN SELECT RAISE(ABORT, 'injected award failure'); END`).Error)
	now := time.Now()
	roll := func() (int, error) { return 1, nil }
	if _, err := resolveBreakthroughWithRoll(1, "USE_INVENTORY", 0, nil, now, roll, -100); err == nil || !strings.Contains(err.Error(), "injected award failure") {
		t.Fatalf("pool write failure did not abort the breakthrough: %v", err)
	}
	var cul model.Cultivation
	contributionMust(t, db.First(&cul, "user_id = ?", 1).Error)
	contributionMust(t, db.First(&item, item.ID).Error)
	if cul.MajorRealm != 1 || item.Quantity != 1 || guardTestBalance(t, 1) != 5000 {
		t.Fatalf("failed pool write changed realm, inventory, or wallet: realm=%d item=%d", cul.MajorRealm, item.Quantity)
	}
	var attempts, packets int64
	contributionMust(t, db.Model(&model.BreakthroughAttempt{}).Count(&attempts).Error)
	contributionMust(t, db.Model(&model.RedPacket{}).Count(&packets).Error)
	if attempts != 0 || packets != 0 {
		t.Fatalf("failed transaction left attempts=%d packets=%d", attempts, packets)
	}

	contributionMust(t, db.Exec("DROP TRIGGER reject_breakthrough_pool_update").Error)
	result, err := resolveBreakthroughWithRoll(1, "USE_INVENTORY", 0, nil, now, roll, -100)
	contributionMust(t, err)
	if !result.IsSuccess || result.RefundPoints != 20 || !result.PoolBurst || result.PoolCurrent != 10 {
		t.Fatalf("retry did not settle the breakthrough and pool together: %+v", result)
	}
	if _, err := resolveBreakthroughWithRoll(1, "USE_INVENTORY", 0, nil, now, roll, -100); !errors.Is(err, storage.ErrConsolidating) {
		t.Fatalf("repeated settlement was not stopped by the cooldown: %v", err)
	}
	contributionMust(t, db.Model(&model.BreakthroughAttempt{}).Count(&attempts).Error)
	contributionMust(t, db.Model(&model.RedPacket{}).Count(&packets).Error)
	pool, err := storage.GetSystemConfigStringChecked("fusion_pool_points")
	contributionMust(t, err)
	if attempts != 1 || packets != 1 || pool != "10" || guardTestBalance(t, 1) != 5020 {
		t.Fatalf("expected one settlement after retries: attempts=%d packets=%d pool=%s", attempts, packets, pool)
	}
}

func TestCultivationStarsTurnsAndSaintPeakBoundaries(t *testing.T) {
	setupGuardTestDB(t)
	for _, c := range []struct {
		major                int
		hours                float64
		wantMajor, wantMinor int
	}{
		{0, 0, 0, 1}, {0, 8.9, 0, 9}, {0, 10, 1, 1},
		{1, 49.999, 1, 9}, {1, 5000, 1, 9},
		{9, 5500, 9, 1}, {9, 8099.999, 9, 10},
		{10, 8100, 10, 1}, {10, 11499.999, 10, 4},
		{11, 22299.999, 11, 9}, {12, 99999, 12, 1},
	} {
		if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{"major_realm": c.major, "minor_realm": 1, "total_audio_time": c.hours, "pill_audio_time": 0}).Error; err != nil {
			t.Fatal(err)
		}
		var cul model.Cultivation
		if err := storage.DB.Where("user_id = ?", 1).First(&cul).Error; err != nil {
			t.Fatal(err)
		}
		SyncCultivationRealm(&cul)
		if cul.MajorRealm != c.wantMajor || cul.MinorRealm != c.wantMinor {
			t.Fatalf("%+v got %d/%d", c, cul.MajorRealm, cul.MinorRealm)
		}
	}
	if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{"major_realm": 5, "minor_realm": 8, "total_audio_time": 1500}).Error; err != nil {
		t.Fatal(err)
	}
	_, err := resolveBreakthroughWithRoll(1, "USE_INVENTORY", 0, nil, time.Now(), func() (int, error) { return 1, nil })
	if !errors.Is(err, storage.ErrBreakthroughNotReady) {
		t.Fatal("eight stars could break through", err)
	}
	if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Update("minor_realm", 9).Error; err != nil {
		t.Fatal(err)
	}
	result, err := resolveBreakthroughWithRoll(1, "USE_INVENTORY", 0, nil, time.Now(), func() (int, error) { return 1, nil })
	if err != nil || result == nil {
		t.Fatal("nine stars could not break through", err)
	}
}
