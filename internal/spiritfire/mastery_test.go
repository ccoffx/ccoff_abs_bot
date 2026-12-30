package spiritfire

import (
	"errors"
	"slices"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"gorm.io/gorm"
)

func checkPlan(t *testing.T, db *gorm.DB, user int64, points, scrolls int, ids ...uint) {
	t.Helper()
	p, err := MasteryPlanFor(db, user)
	must(t, err)
	slices.Sort(p.IDs)
	if p.Points != points || p.Scrolls != scrolls || !slices.Equal(p.IDs, ids) {
		t.Fatalf("user %d plan %+v, want %d points, %d scrolls and %v", user, p, points, scrolls, ids)
	}
}

func TestMasteryUpgradePreservesDailyAndSchedule(t *testing.T) {
	db, start := fixture(t)
	now := start.AddDate(0, 0, 9)
	// Simulate the old schema and the active single flame, with no mastery.
	must(t, db.Exec("ALTER TABLE spirit_fire_states DROP COLUMN mastery_upgrade_day").Error)
	must(t, db.Migrator().DropTable(&model.SpiritFireMasteryHistory{}))
	own(t, db, 5, 1, start)
	must(t, SaveLoadout(db, 1, []uint{5}, start))
	var before []model.SpiritFireDaily
	for i := 1; i <= 9; i++ {
		snap, err := Snapshot(db, 1, Day(start.AddDate(0, 0, i)))
		must(t, err)
		if snap.EffectivePercent() != 18 {
			t.Fatal(snap)
		}
		before = append(before, snap)
	}
	// Player 2 sold a mastered flame to 3. Neither currently has mastery.
	own(t, db, 19, 3, now)
	must(t, db.Create(&model.SpiritFireMastery{UserID: 2, FireID: 19, CreatedAt: start}).Error)
	must(t, db.Create(&model.SpiritFireDaily{UserID: 2, DayKey: Day(now), FireIDs: "[19]", Percent: 10}).Error)
	must(t, db.Create(&[]model.SpiritFireQuote{
		{ID: "legacy", Action: "learn", UserID: 1, FireID: 5}, {ID: "receipt", Action: "learn", Done: true}, {ID: "other", Action: "seek"},
	}).Error)
	must(t, db.AutoMigrate(Models()...))
	must(t, Initialize(db, now))
	checkPlan(t, db, 1, 1500, 1, 5)
	checkPlan(t, db, 2, 500, 0)
	checkPlan(t, db, 3, 0, 0)
	var after []model.SpiritFireDaily
	must(t, db.Where("user_id = ?", 1).Order("day_key").Find(&after).Error)
	if !slices.Equal(before, after) {
		t.Fatal("migration changed historical earnings")
	}
	next, rate, err := PreviewDay(db, 1, Tomorrow(now))
	must(t, err)
	if !slices.Equal(next, []uint{5}) || rate != 18 {
		t.Fatal(next, rate)
	}
	var quotes []string
	must(t, db.Model(&model.SpiritFireQuote{}).Order("id").Pluck("id", &quotes).Error)
	if !slices.Equal(quotes, []string{"other", "receipt"}) {
		t.Fatal(quotes)
	}
	var u model.User
	must(t, db.Where("telegram_id=1").First(&u).Error)
	var w model.SpiritFireWallet
	must(t, db.First(&w, 1).Error)
	if u.Points != 100000 || w.Scrolls != 100 {
		t.Fatal("migration charged resources")
	}

	release, err := Quote(db, 1, 5, "release", now)
	must(t, err)
	must(t, Confirm(db, 1, release.ID, now))
	own(t, db, 5, 1, now.Add(time.Minute))
	must(t, Initialize(db, now.Add(2*time.Minute)))
	checkPlan(t, db, 1, 500, 0)
	today, err := Snapshot(db, 1, Day(now))
	must(t, err)
	if today.EffectivePercent() != 18 {
		t.Fatal(today)
	}
	next, err = LoadoutAt(db, 1, Tomorrow(now))
	must(t, err)
	if len(next) != 0 {
		t.Fatal(next)
	}
}

func TestMasteryUpgradeRespectsOwnershipAndPendingLoadout(t *testing.T) {
	db, start := fixture(t)
	now := start.AddDate(0, 0, 1)
	must(t, db.Model(&model.SpiritFireState{}).Where("id = 1").Update("mastery_upgrade_day", "").Error)
	own(t, db, 5, 1, start)
	own(t, db, 14, 1, now)
	own(t, db, 15, 1, start)
	own(t, db, 19, 2, now)
	must(t, db.Create(&model.SpiritFireMastery{UserID: 1, FireID: 15, CreatedAt: start}).Error)
	must(t, db.Create(&model.SpiritFireDaily{UserID: 1, DayKey: Day(now), FireIDs: "[5]", Percent: 18}).Error)
	must(t, SaveLoadout(db, 1, []uint{14}, now))
	// Sold and reacquired today. A snapshot alone is not proof of current use.
	must(t, db.Create(&model.SpiritFireDaily{UserID: 2, DayKey: Day(now), FireIDs: "[19]", Percent: 10}).Error)
	must(t, Initialize(db, now))
	checkPlan(t, db, 1, 4500, 3, 5, 14, 15)
	checkPlan(t, db, 2, 0, 0)
	must(t, Equip(db, 1, []uint{14}, now))
}

func TestMasteryQuotesAndEquipGuards(t *testing.T) {
	db, now := fixture(t)
	own(t, db, 5, 1, now)
	own(t, db, 14, 1, now)
	q, err := Quote(db, 1, 5, "learn", now)
	must(t, err)
	must(t, CancelQuote(db, 1, q.ID, "learn"))
	if err := Confirm(db, 1, q.ID, now); err == nil {
		t.Fatal("cancelled quote accepted")
	}
	q, err = Quote(db, 1, 5, "learn", now)
	must(t, err)
	if err := Confirm(db, 1, q.ID, q.ExpiresAt); err == nil {
		t.Fatal("expired quote accepted")
	}
	own(t, db, 5, 1, now.Add(time.Second))
	if err := Confirm(db, 1, q.ID, now.Add(time.Minute)); !errors.Is(err, ErrChanged) {
		t.Fatalf("old ownership: %v", err)
	}
	checkPlan(t, db, 1, 0, 0)
	if Equip(db, 1, []uint{5}, now) == nil {
		t.Fatal("unmastered single equipped")
	}
	learn(t, db, 1, 5, now)
	if Equip(db, 1, []uint{5, 14}, now) == nil {
		t.Fatal("unmastered fusion equipped")
	}
	must(t, Equip(db, 1, []uint{5}, now))
	learn(t, db, 1, 14, now)
	must(t, Equip(db, 1, []uint{5, 14}, now))
	checkPlan(t, db, 1, 3000, 2, 5, 14)
	q, err = Quote(db, 1, 5, "release", now)
	must(t, err)
	must(t, Confirm(db, 1, q.ID, now))
	checkPlan(t, db, 1, 1500, 1, 14)
	next, err := LoadoutAt(db, 1, Tomorrow(now))
	must(t, err)
	if !slices.Equal(next, []uint{14}) {
		t.Fatal(next)
	}
	must(t, Equip(db, 1, nil, now))
	must(t, db.Transaction(func(tx *gorm.DB) error { return ReleaseUserInTx(tx, 1, now) }))
	must(t, db.Unscoped().Where("telegram_id=1").Delete(&model.User{}).Error)
	must(t, db.Create(&model.User{TelegramID: 1, Username: "recreated", AbsUserID: "new", IsWhitelist: true, AccountType: "formal"}).Error)
	checkPlan(t, db, 1, 500, 0)
}
