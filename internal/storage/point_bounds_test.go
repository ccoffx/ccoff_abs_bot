package storage

import (
	"math"
	"strconv"
	"testing"

	"ccoff-abs-bot/internal/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestAdminAdjustmentBounds(t *testing.T) {
	for _, delta := range []int{math.MinInt, -5001, -5000, 5000, 5001, math.MaxInt} {
		if AdminAdjustSingleLimitExceeded(delta) != (delta != -5000 && delta != 5000) {
			t.Errorf("single delta=%d", delta)
		}
	}
	for _, tc := range []struct {
		total, delta int
		exceeded     bool
	}{
		{0, math.MinInt, true}, {1, math.MaxInt, true}, {math.MaxInt, 1, true}, {15000, -5000, false}, {15001, 5000, true},
	} {
		if AdminAdjustDailyLimitExceeded(tc.total, tc.delta) != tc.exceeded {
			t.Errorf("total=%d delta=%d", tc.total, tc.delta)
		}
	}
}

func TestPointStorageBounds(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.AutoMigrate(&model.User{}, &model.PointTransaction{}, &model.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{TelegramID: 7, Points: 1}).Error; err != nil {
		t.Fatal(err)
	}
	for _, delta := range []int{math.MinInt, math.MaxInt} {
		if err := db.Transaction(func(tx *gorm.DB) error { return ApplyPointDeltaInTx(tx, 7, delta, "test", "", "", "") }); err == nil {
			t.Errorf("accepted delta %d", delta)
		}
	}
	var user model.User
	if err := db.First(&user, "telegram_id = ?", 7).Error; err != nil || user.Points != 1 {
		t.Errorf("balance=%d err=%v", user.Points, err)
	}
	var n int64
	if err := db.Model(&model.PointTransaction{}).Count(&n).Error; err != nil || n != 0 {
		t.Errorf("transactions=%d err=%v", n, err)
	}
	for _, delta := range []int{math.MaxInt - 1, -math.MaxInt} {
		if err := db.Transaction(func(tx *gorm.DB) error { return ApplyPointDeltaInTx(tx, 7, delta, "test", "", "", "") }); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.First(&user, "telegram_id = ?", 7).Error; err != nil || user.Points != 0 {
		t.Fatalf("final balance=%d err=%v", user.Points, err)
	}
	if err := db.Exec("CREATE UNIQUE INDEX test_pool_key ON system_configs(key) WHERE deleted_at IS NULL").Error; err != nil {
		t.Fatal(err)
	}
	for _, v := range []int{-1, math.MaxInt} {
		if err := UpsertSystemConfigValueInTx(db, "fusion_pool_points", strconv.Itoa(v)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := AddPointsToFusionPoolInTx(db, 1); err == nil {
			t.Errorf("accepted pool %d", v)
		}
	}
}
