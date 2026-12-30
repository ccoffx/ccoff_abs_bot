package spiritfire

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/textfmt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func fixture(t *testing.T) (*gorm.DB, time.Time) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fire.db")+"?_journal_mode=WAL&_busy_timeout=5000"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sql, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sql.SetMaxOpenConns(4)
	t.Cleanup(func() { sql.Close() })
	all := append(Models(), &model.User{}, &model.Cultivation{}, &model.ListeningAbuseRecord{}, &model.PointTransaction{}, &model.AuditLog{}, &model.DailyListeningStat{}, &model.MarketplaceListing{}, &model.MarketplaceSecret{})
	if err := db.AutoMigrate(all...); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, Location)
	if err := Initialize(db, now); err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 3; id++ {
		must(t, db.Create(&model.User{TelegramID: id, Username: fmt.Sprint("u", id), AbsUserID: fmt.Sprint("abs", id), IsWhitelist: true, Points: 100000, AccountType: "formal"}).Error)
		must(t, db.Create(&model.Cultivation{UserID: id, MajorRealm: 2}).Error)
		must(t, db.Create(&model.SpiritFireWallet{UserID: id, Scrolls: 100}).Error)
	}
	return db, now
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setNoticeGroup(t *testing.T, chatID int64) {
	t.Helper()
	previous := config.AppConfig
	config.AppConfig = &config.Config{NoticeGroupID: chatID}
	t.Cleanup(func() { config.AppConfig = previous })
}

func TestRequiredSchemaCannotBeSkipped(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "incomplete.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	must(t, err)
	t.Cleanup(func() { conn.Close() })
	now := time.Now()
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"prepare activity", func() error { return PrepareEvent(db, "boss:one", now) }},
		{"settle activity", func() error { return AwardInTx(db, "boss:one", []int64{1}, true, now) }},
		{"release user assets", func() error { return ReleaseUserInTx(db, 1, now) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); err == nil {
				t.Fatal("missing spirit fire schema silently skipped")
			}
		})
	}
}

func TestActivitySettlementRequiresItsSnapshot(t *testing.T) {
	db, now := fixture(t)
	if err := AwardInTx(db, "boss:missing", []int64{1}, true, now); err == nil {
		t.Fatal("activity without a creation-time snapshot was settled")
	}
}
func own(t *testing.T, db *gorm.DB, id uint, user int64, now time.Time) {
	t.Helper()
	must(t, db.Model(&model.SpiritFire{}).Where("id = ?", id).Updates(map[string]any{"owner_id": user, "acquired_at": now}).Error)
}
func learn(t *testing.T, db *gorm.DB, user int64, id uint, now time.Time) {
	t.Helper()
	q, err := Quote(db, user, id, "learn", now)
	must(t, err)
	must(t, Confirm(db, user, q.ID, now))
	must(t, Confirm(db, user, q.ID, now))
}

func TestCatalogAndBonus(t *testing.T) {
	db, now := fixture(t)
	var fs []model.SpiritFire
	must(t, db.Find(&fs).Error)
	if len(fs) != 23 {
		t.Fatal(len(fs))
	}
	sum := 0
	r := DefaultRules()
	if r.Percents != [4]int{10, 12, 15, 18} {
		t.Fatal("unexpected default rates", r.Percents)
	}
	for _, f := range fs {
		if f.Rank > 1 {
			sum += r.Percents[f.Grade]
		}
	}
	if sum != 294 {
		t.Fatal(sum)
	}
	for _, tc := range []struct {
		raw, base float64
		p         float64
		want      float64
	}{
		{0, 0, 235.2, 0},
		{4, 4, 235.2, 9.408},
		{8, 6.4, 50, 3.2},
		{8, 6.4, 0, 0},
		{15, 8, 235.2, 18.816},
		{18, 8.5, 235.2, 19.992},
		{18 + 1.0/3600, 8.5, 235.2, 19.992},
		{24, 8.5, 235.2, 19.992},
	} {
		stat := model.DailyListeningStat{DayKey: Day(now), CappedSeconds: tc.raw * 3600, EffectiveHours: tc.base}
		if got := DailyBonus(stat, tc.p, Day(now)); math.Abs(got-tc.want) > 1e-9 {
			t.Fatalf("%+v: %v", tc, got)
		}
	}
}
func TestCurrentMasteryAndStaleQuotes(t *testing.T) {
	db, now := fixture(t)
	own(t, db, 19, 1, now)
	own(t, db, 14, 1, now)
	own(t, db, 15, 1, now)
	qA, err := Quote(db, 1, 19, "learn", now)
	must(t, err)
	qB, err := Quote(db, 1, 14, "learn", now)
	must(t, err)
	must(t, Confirm(db, 1, qA.ID, now))
	if err := Confirm(db, 1, qB.ID, now); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale free quote: %v", err)
	}
	// Losing the last mastery invalidates both the free and paid quotes.
	paid, err := Quote(db, 1, 14, "learn", now)
	must(t, err)
	release, err := Quote(db, 1, 19, "release", now)
	must(t, err)
	must(t, Confirm(db, 1, release.ID, now))
	for _, q := range []model.SpiritFireQuote{qB, paid} {
		if err := Confirm(db, 1, q.ID, now); !errors.Is(err, ErrChanged) {
			t.Fatalf("stale price: %v", err)
		}
	}
	qB, err = Quote(db, 1, 14, "learn", now)
	must(t, err)
	if qB.Points != 500 || qB.Scrolls != 0 {
		t.Fatal(qB)
	}
	must(t, Confirm(db, 1, qB.ID, now))
	must(t, Confirm(db, 1, qB.ID, now))
	own(t, db, 19, 1, now.Add(time.Minute))
	qA, err = Quote(db, 1, 19, "learn", now.Add(time.Minute))
	must(t, err)
	if qA.Points != 1500 || qA.Scrolls != 1 {
		t.Fatal(qA)
	}
	must(t, Confirm(db, 1, qA.ID, now.Add(time.Minute)))
	qC, err := Quote(db, 1, 15, "learn", now)
	must(t, err)
	if qC.Points != 3000 || qC.Scrolls != 2 {
		t.Fatal(qC)
	}
	var u model.User
	must(t, db.Where("telegram_id = 1").First(&u).Error)
	if u.Points != 98000 {
		t.Fatal(u.Points)
	}
	var w model.SpiritFireWallet
	must(t, db.First(&w, 1).Error)
	if w.Scrolls != 99 {
		t.Fatal(w.Scrolls)
	}
}
func TestConcurrentLearningCannotDoubleFree(t *testing.T) {
	db, now := fixture(t)
	own(t, db, 19, 1, now)
	own(t, db, 14, 1, now)
	a, err := Quote(db, 1, 19, "learn", now)
	must(t, err)
	b, err := Quote(db, 1, 14, "learn", now)
	must(t, err)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, q := range []model.SpiritFireQuote{a, b} {
		wg.Add(1)
		go func(q model.SpiritFireQuote) { defer wg.Done(); errs <- Confirm(db, 1, q.ID, now) }(q)
	}
	wg.Wait()
	close(errs)
	success, stale := 0, 0
	for e := range errs {
		if e == nil {
			success++
		} else if errors.Is(e, ErrChanged) {
			stale++
		} else {
			t.Fatal(e)
		}
	}
	if success != 1 || stale != 1 {
		t.Fatalf("success=%d stale=%d", success, stale)
	}
}
func TestDailySnapshotHistoryAndFullFusion(t *testing.T) {
	db, now := fixture(t)
	ids := []uint{}
	for id := uint(2); id <= 23; id++ {
		own(t, db, id, 1, now)
		must(t, db.Create(&model.SpiritFireMastery{UserID: 1, FireID: id, CreatedAt: now}).Error)
		ids = append(ids, id)
	}
	must(t, Equip(db, 1, ids, now))
	must(t, db.Transaction(func(tx *gorm.DB) error {
		must(t, Lock(tx))
		s, err := Snapshot(tx, 1, Day(now))
		must(t, err)
		if s.Percent != 0 {
			t.Fatal(s)
		}
		return nil
	}))
	next := now.AddDate(0, 0, 1)
	stat := model.DailyListeningStat{UserID: 1, DayKey: Day(next), RawSeconds: 18 * 3600, CappedSeconds: 18 * 3600, EffectiveHours: 8.5}
	must(t, db.Create(&stat).Error)
	must(t, db.Transaction(func(tx *gorm.DB) error { must(t, Lock(tx)); return RefreshDaily(tx, &stat, 8.5, next) }))
	if math.Abs(stat.SpiritFireHours-19.992) > 1e-9 {
		t.Fatal(stat)
	}
	must(t, Equip(db, 1, nil, next))
	own(t, db, 19, 2, next)
	// Historical raw/retreat corrections recompute using the old immutable rate.
	stat.RawSeconds = 8 * 3600
	stat.CappedSeconds = 8 * 3600
	stat.EffectiveHours = 6.4
	must(t, db.Transaction(func(tx *gorm.DB) error { must(t, Lock(tx)); return RefreshDaily(tx, &stat, 7.2, next.AddDate(0, 0, 1)) }))
	if math.Abs(stat.SpiritFireHours-15.0528) > 1e-9 {
		t.Fatal(stat.SpiritFireHours)
	}
	must(t, db.Transaction(func(tx *gorm.DB) error {
		must(t, Lock(tx))
		s, err := Snapshot(tx, 1, Day(next.AddDate(0, 0, 1)))
		must(t, err)
		if s.Percent != 0 {
			t.Fatal(s)
		}
		return nil
	}))
	must(t, db.Transaction(func(tx *gorm.DB) error {
		s, err := Snapshot(tx, 1, Day(now.AddDate(0, 0, -1)))
		must(t, err)
		if s.Percent != 0 || s.ID != 0 {
			t.Fatal(s)
		}
		return nil
	}))
}

func TestFusionEfficiencyUsesDailyLoadoutAndBalanceDate(t *testing.T) {
	db, now := fixture(t)
	balanceDay := Tomorrow(now)
	must(t, db.Model(&model.SpiritFireState{}).Where("id = ?", 1).Update("bonus_balance_day", balanceDay).Error)
	must(t, db.Create(&model.SpiritFireLoadout{UserID: 1, EffectiveDay: Day(now), FireIDs: "[6,19]"}).Error)
	must(t, db.Create(&model.SpiritFireLoadout{UserID: 2, EffectiveDay: balanceDay, FireIDs: "[2]"}).Error)
	must(t, db.Create(&model.SpiritFireLoadout{UserID: 3, EffectiveDay: balanceDay, FireIDs: "[19,6]"}).Error)
	for _, tc := range []struct {
		user int64
		day  string
		want float64
	}{
		{1, Day(now), 25},
		{1, balanceDay, 20},
		{2, balanceDay, 18},
		{3, balanceDay, 20},
	} {
		snap, err := Snapshot(db, tc.user, tc.day)
		must(t, err)
		if got := snap.EffectivePercent(); got != tc.want {
			t.Fatalf("user=%d day=%s: effective rate=%g want=%g", tc.user, tc.day, got, tc.want)
		}
	}
}

func TestLegacyBonusSchemaKeepsExistingSnapshotOnUpgrade(t *testing.T) {
	db, now := fixture(t)
	upgrade := now.AddDate(0, 0, 1)
	must(t, db.Exec("ALTER TABLE spirit_fire_states DROP COLUMN bonus_balance_day").Error)
	must(t, db.Exec("ALTER TABLE spirit_fire_dailies DROP COLUMN fusion_efficiency_percent").Error)
	old := DefaultRules()
	old.Percents = [4]int{20, 25, 30, 35}
	must(t, db.Model(&model.SpiritFireRules{}).Where("effective_day = ?", Day(now)).Update("json", Encode(old)).Error)
	must(t, db.Exec("INSERT INTO spirit_fire_dailies (user_id, day_key, fire_ids, percent) VALUES (?, ?, ?, ?)",
		1, Day(now), "[6,19]", 50).Error)
	must(t, db.Exec("INSERT INTO spirit_fire_dailies (user_id, day_key, fire_ids, percent) VALUES (?, ?, ?, ?)",
		1, Day(upgrade), "[6,19]", 50).Error)
	must(t, db.Create(&model.SpiritFireLoadout{UserID: 1, EffectiveDay: Day(now), FireIDs: "[6,19]"}).Error)

	must(t, db.AutoMigrate(Models()...))
	must(t, Initialize(db, upgrade))
	historical, err := Snapshot(db, 1, Day(now))
	must(t, err)
	if historical.EffectivePercent() != 50 {
		t.Fatalf("upgrade changed the settled 50%% snapshot: %+v", historical)
	}
	current, err := Snapshot(db, 1, Day(upgrade))
	must(t, err)
	if current.EffectivePercent() != 20 {
		t.Fatalf("cutover day did not use new rates and fusion efficiency: %+v", current)
	}
}

func TestRefreshDailyUsesOrdinaryCultivationAndKeepsAdditiveBonus(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		raw, credited, ordinary, base float64
		percent                       int
		wantBonus, wantTotal          float64
	}{
		{"exactly eighteen hours reaches the maximum bonus", 18 * 3600, 18 * 3600, 8.5, 8.5, 294, 24.99, 33.49},
		{"zero credit cannot generate fire rewards", 3600, 0, 0, 0, 294, 0, 0},
		{"raw report over eighteen hours uses the actual credited base", 20 * 3600, 12 * 3600, 7.314285714285715, 7.314285714285715, 100, 7.314285714285715, 14.62857142857143},
		{"retreat is added independently", 8 * 3600, 8 * 3600, 6.4, 7.2, 294, 18.816, 26.016},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, now := fixture(t)
			must(t, db.Create(&model.SpiritFireDaily{UserID: 1, DayKey: Day(now), FireIDs: "[]", Percent: tc.percent}).Error)
			stat := model.DailyListeningStat{
				UserID: 1, DayKey: Day(now), RawSeconds: tc.raw,
				CappedSeconds: tc.credited, EffectiveHours: tc.ordinary,
				BaseCultivationHours: 8.5, SpiritFireHours: 91.45,
			}
			must(t, db.Create(&stat).Error)
			for retry := 0; retry < 2; retry++ {
				must(t, db.Transaction(func(tx *gorm.DB) error {
					must(t, Lock(tx))
					return RefreshDaily(tx, &stat, tc.base, now)
				}))
				var saved model.DailyListeningStat
				must(t, db.First(&saved, stat.ID).Error)
				if math.Abs(saved.SpiritFireHours-tc.wantBonus) > 1e-9 || math.Abs(saved.BaseCultivationHours+saved.SpiritFireHours-tc.wantTotal) > 1e-9 {
					t.Fatalf("bonus=%g total=%g; want bonus=%g total=%g", saved.SpiritFireHours, saved.BaseCultivationHours+saved.SpiritFireHours, tc.wantBonus, tc.wantTotal)
				}
				if saved.RawSeconds != tc.raw || saved.CappedSeconds != tc.credited || saved.EffectiveHours != tc.ordinary {
					t.Fatalf("fire refresh changed listening statistics: %+v", saved)
				}
			}
		})
	}
}
func TestLearningFailureRollsBackScrollsAndAudit(t *testing.T) {
	db, now := fixture(t)
	own(t, db, 19, 1, now)
	own(t, db, 14, 1, now)
	learn(t, db, 1, 19, now)
	q, err := Quote(db, 1, 14, "learn", now)
	must(t, err)
	must(t, db.Model(&model.User{}).Where("telegram_id = 1").Update("points", 0).Error)
	if err := Confirm(db, 1, q.ID, now); err == nil {
		t.Fatal("expected insufficient points")
	}
	var w model.SpiritFireWallet
	must(t, db.First(&w, 1).Error)
	if w.Scrolls != 100 {
		t.Fatal(w)
	}
	n, err := MasteryCount(db, 1)
	must(t, err)
	if n != 1 {
		t.Fatal(n)
	}
	must(t, db.Exec("DROP TABLE spirit_fire_masteries").Error)
	if _, err := Quote(db, 1, 14, "learn", now); err == nil {
		t.Fatal("read error treated as zero masteries")
	}
}
func TestEventSnapshotAndIdempotentAwards(t *testing.T) {
	db, now := fixture(t)
	rules := DefaultRules()
	rules.BossChance = 100
	rules.ScrollChance = 100
	must(t, db.Model(&model.SpiritFireRules{}).Where("effective_day = ?", Day(now)).Update("json", Encode(rules)).Error)
	must(t, PrepareEvent(db, "boss:one", now))
	must(t, db.Model(&model.SpiritFireRules{}).Where("effective_day = ?", Day(now)).Update("json", Encode(DefaultRules())).Error)
	// An existing owner and a nonowner are both eligible, duplicates ignored.
	own(t, db, 19, 1, now)
	for i := 0; i < 2; i++ {
		must(t, db.Transaction(func(tx *gorm.DB) error { return AwardInTx(tx, "boss:one", []int64{1, 1, 2}, true, now) }))
	}
	var event model.SpiritFireEvent
	must(t, db.First(&event, "id = ?", "boss:one").Error)
	if !event.Settled {
		t.Fatal(event)
	}
	var n int64
	must(t, db.Model(&model.SpiritFire{}).Where("owner_id <> 0").Count(&n).Error)
	if n != 2 {
		t.Fatal(n)
	}
	for _, id := range []int64{1, 2} {
		var w model.SpiritFireWallet
		must(t, db.First(&w, id).Error)
		if w.Scrolls != 101 {
			t.Fatal(w)
		}
	}
	// When every flame is held, scrolls still drop.
	must(t, db.Model(&model.SpiritFire{}).Where("rank > 1").Update("owner_id", 1).Error)
	must(t, db.Model(&model.SpiritFireRules{}).Where("effective_day = ?", Day(now)).Update("json", Encode(rules)).Error)
	must(t, PrepareEvent(db, "realm:all", now))
	must(t, db.Transaction(func(tx *gorm.DB) error { return AwardInTx(tx, "realm:all", []int64{2}, false, now) }))
	var w model.SpiritFireWallet
	must(t, db.First(&w, 2).Error)
	if w.Scrolls != 102 {
		t.Fatal(w)
	}
}

func TestActivityFireAnnouncements(t *testing.T) {
	const groupID int64 = -100
	for _, tc := range []struct {
		event        string
		boss         bool
		activityChat int64
		source       string
		wantChats    []int64
	}{
		{"boss:same-group", true, groupID, "世界 Boss", []int64{groupID}},
		{"realm:other-group", false, -200, "高阶宗门秘境", []int64{-200, groupID}},
	} {
		t.Run(tc.event, func(t *testing.T) {
			db, now := fixture(t)
			setNoticeGroup(t, groupID)
			rules := DefaultRules()
			rules.BossChance, rules.RealmChance, rules.ScrollChance = 100, 100, 0
			must(t, db.Model(&model.SpiritFireRules{}).Where("effective_day = ?", Day(now)).Update("json", Encode(rules)).Error)
			must(t, PrepareEvent(db, tc.event, now, tc.activityChat))
			for i := 0; i < 2; i++ {
				must(t, db.Transaction(func(tx *gorm.DB) error {
					return AwardInTx(tx, tc.event, []int64{1}, tc.boss, now)
				}))
			}

			var fire model.SpiritFire
			must(t, db.Where("owner_id = ?", 1).First(&fire).Error)
			var notices []model.SpiritFireNotice
			must(t, db.Where("user_id < 0").Order("id").Find(&notices).Error)
			if len(notices) != len(tc.wantChats) {
				t.Fatalf("unexpected group notices: %+v", notices)
			}
			must(t, db.Model(&model.User{}).Where("telegram_id = ?", 1).Update("nickname", "异火道友").Error)
			for i, notice := range notices {
				text := RenderNoticeText(db, notice.Text)
				if notice.UserID != tc.wantChats[i] || !strings.Contains(text, tc.source) ||
					!strings.Contains(text, fire.Name) || !strings.Contains(text, textfmt.TelegramNameMention(1, "异火道友", textfmt.TelegramNameMaxUTF16)+"通过") {
					t.Fatalf("unexpected group notice: %+v", notice)
				}
			}
		})
	}
}

func TestCashoutAndInactiveLifecycle(t *testing.T) {
	db, now := fixture(t)
	own(t, db, 19, 1, now)
	learn(t, db, 1, 19, now)
	q, err := Quote(db, 1, 19, "cashout", now)
	must(t, err)
	if q.Points != 1200 {
		t.Fatal(q)
	}
	must(t, Confirm(db, 1, q.ID, now))
	must(t, Confirm(db, 1, q.ID, now))
	var u model.User
	must(t, db.Where("telegram_id = 1").First(&u).Error)
	if u.Points != 101200 {
		t.Fatal(u.Points)
	}
	n, err := MasteryCount(db, 1)
	must(t, err)
	if n != 0 {
		t.Fatal(n)
	}
	own(t, db, 19, 1, now.AddDate(0, 0, -31))
	learn(t, db, 1, 19, now)
	stat := model.DailyListeningStat{UserID: 1, AbsUserID: "abs1", DayKey: Day(now), LastFetchedAt: now, RawSeconds: 0}
	must(t, db.Create(&stat).Error)
	must(t, SweepOwner(db, 1, false, now))
	var f model.SpiritFire
	must(t, db.First(&f, 19).Error)
	if f.GraceAt != nil {
		t.Fatal("unrefreshed owner warned")
	}
	must(t, SweepOwner(db, 1, true, now))
	must(t, db.First(&f, 19).Error)
	if f.GraceAt == nil {
		t.Fatal("grace missing")
	}
	later := now.AddDate(0, 0, 8)
	must(t, db.Model(&stat).Update("last_fetched_at", later).Error)
	must(t, SweepOwner(db, 1, true, later))
	must(t, db.First(&f, 19).Error)
	checkPlan(t, db, 1, 500, 0)
	if f.OwnerID != 0 {
		t.Fatal(f)
	}
}

func TestRulesConfirmationNextDayAndEligibilityFailures(t *testing.T) {
	db, now := fixture(t)
	if _, err := RulesQuote(db, 1, DefaultRules(), now); err == nil {
		t.Fatal("ordinary user configured rewards")
	}
	must(t, db.Model(&model.User{}).Where("telegram_id = 1").Update("role", "super_admin").Error)
	r := DefaultRules()
	r.BossChance = 100
	r.ScrollChance = 100
	r.Percents[3] = 20
	q, err := RulesQuote(db, 1, r, now)
	must(t, err)
	must(t, Confirm(db, 1, q.ID, now))
	must(t, Confirm(db, 1, q.ID, now))
	today, err := RulesAt(db, Day(now))
	must(t, err)
	if today.BossChance != 3 || today.RealmChance != 3 {
		t.Fatal(today)
	}
	next, err := RulesAt(db, Tomorrow(now))
	must(t, err)
	if next.BossChance != 100 || next.Percents[3] != 20 {
		t.Fatal(next)
	}
	for _, raw := range []string{`{}`, `{"boss_percent":1,"realm_percent":1,"scroll_percent":10,"prices":[1,2,3,4],"percents":[5,8,10]}`, `{"boss_percent":101,"realm_percent":1,"scroll_percent":10,"prices":[1,2,3,4],"percents":[5,8,10,12]}`} {
		if _, err := ParseRules(raw); err == nil {
			t.Fatal("invalid config accepted", raw)
		}
	}
	must(t, db.Model(&model.User{}).Where("telegram_id = 2").Update("account_type", "trial").Error)
	ok, err := Eligible(db, 2, now)
	must(t, err)
	if ok {
		t.Fatal("trial eligible")
	}
	must(t, db.Model(&model.Cultivation{}).Where("user_id = 3").Update("major_realm", 1).Error)
	ok, err = Eligible(db, 3, now)
	must(t, err)
	if ok {
		t.Fatal("low realm eligible")
	}
	must(t, db.Exec("DROP TABLE listening_abuse_records").Error)
	if _, err := Eligible(db, 1, now); err == nil {
		t.Fatal("account read failure ignored")
	}
}
func TestConcurrentEventsCannotDuplicateLastFlame(t *testing.T) {
	db, now := fixture(t)
	r := DefaultRules()
	r.BossChance = 100
	r.ScrollChance = 0
	must(t, db.Model(&model.SpiritFireRules{}).Where("effective_day = ?", Day(now)).Update("json", Encode(r)).Error)
	must(t, db.Model(&model.SpiritFire{}).Where("rank > 1 AND id <> 19").Updates(map[string]any{"owner_id": 3, "acquired_at": now}).Error)
	must(t, PrepareEvent(db, "boss:a", now))
	must(t, PrepareEvent(db, "boss:b", now))
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, key := range []string{"boss:a", "boss:b"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			errs <- db.Transaction(func(tx *gorm.DB) error { return AwardInTx(tx, key, []int64{1, 2}, true, now) })
		}(key)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	var events []model.SpiritFireEvent
	must(t, db.Find(&events).Error)
	wins := 0
	for _, e := range events {
		var result AwardResult
		must(t, json.Unmarshal([]byte(e.ResultJSON), &result))
		if result.FireID != 0 {
			wins++
			if result.FireID != 19 {
				t.Fatal(result)
			}
		}
	}
	if wins != 1 {
		t.Fatal("last flame awarded multiple times", wins)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return AwardInTx(tx, "boss:missing", []int64{1}, true, now) }); err == nil {
		t.Fatal("missing activity snapshot ignored")
	}
}
func TestGraceRecoveryAndDeletedAccountLosesMastery(t *testing.T) {
	db, now := fixture(t)
	own(t, db, 19, 1, now.AddDate(0, 0, -31))
	learn(t, db, 1, 19, now)
	stat := model.DailyListeningStat{UserID: 1, AbsUserID: "abs1", DayKey: Day(now), LastFetchedAt: now}
	must(t, db.Create(&stat).Error)
	must(t, SweepOwner(db, 1, true, now))
	must(t, db.Model(&stat).Update("raw_seconds", 600).Error)
	must(t, SweepOwner(db, 1, true, now.Add(time.Hour)))
	var f model.SpiritFire
	must(t, db.First(&f, 19).Error)
	if f.OwnerID != 1 || f.GraceAt != nil {
		t.Fatal(f)
	}
	must(t, db.Where("telegram_id = 1").Delete(&model.User{}).Error)
	must(t, SweepOwner(db, 1, false, now.Add(2*time.Hour)))
	must(t, db.First(&f, 19).Error)
	if f.OwnerID != 0 {
		t.Fatal(f)
	}
	n, err := MasteryCount(db, 1)
	must(t, err)
	if n != 0 {
		t.Fatal(n)
	}
}

func TestPersistedDefaultBonusUpgrade(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		customRates := [4]int{21, 26, 31, 36}
		for _, rates := range [][4]int{{5, 8, 10, 12}, {20, 25, 30, 35}, customRates} {
			t.Run(fmt.Sprintf("rates=%v/scheduled=%v", rates, scheduled), func(t *testing.T) {
				db, now := fixture(t)
				upgrade := now.AddDate(0, 0, 1)
				old := DefaultRules()
				old.Percents = rates
				old.BossChance = 7
				custom := rates == customRates
				must(t, db.Model(&model.SpiritFireState{}).Where("id = 1").Updates(map[string]any{
					"default_bonus_upgrade_day": Day(now), "bonus_balance_day": "",
				}).Error)
				must(t, db.Model(&model.SpiritFireRules{}).Where("effective_day = ?", Day(now)).Update("json", Encode(old)).Error)
				// An already scheduled rule retains its other settings.
				future := old
				future.ScrollChance = 17
				if scheduled {
					must(t, db.Create(&model.SpiritFireRules{EffectiveDay: Tomorrow(upgrade), JSON: Encode(future)}).Error)
				}
				must(t, db.Create(&model.SpiritFireDaily{UserID: 1, DayKey: Day(now), Percent: 186}).Error)
				must(t, Initialize(db, upgrade))
				historical, err := RulesAt(db, Day(now))
				must(t, err)
				if historical != old {
					t.Fatalf("historical rules changed: %+v", historical)
				}
				today, err := RulesAt(db, Day(upgrade))
				must(t, err)
				wantToday := old
				if !custom {
					wantToday.Percents = [4]int{10, 12, 15, 18}
				}
				if today != wantToday {
					t.Fatalf("cutover rules=%+v want=%+v", today, wantToday)
				}
				next, err := RulesAt(db, Tomorrow(upgrade))
				must(t, err)
				want := old
				if scheduled {
					want = future
				}
				if !custom {
					want.Percents = [4]int{10, 12, 15, 18}
				}
				if next != want {
					t.Fatalf("next rules=%+v want=%+v", next, want)
				}
				var snapshot model.SpiritFireDaily
				must(t, db.Where("user_id = 1").First(&snapshot).Error)
				if snapshot.Percent != 186 {
					t.Fatal("historical snapshot changed", snapshot)
				}
				var state model.SpiritFireState
				must(t, db.First(&state, 1).Error)
				if state.BonusBalanceDay != Day(upgrade) {
					t.Fatal("unexpected balance date", state.BonusBalanceDay)
				}
				stat := model.DailyListeningStat{DayKey: Day(now), CappedSeconds: 24 * 3600, EffectiveHours: 8.5}
				if got := DailyBonus(stat, snapshot.EffectivePercent(), state.BonusBalanceDay); math.Abs(got-28.83) > 1e-9 {
					t.Fatalf("historical day lost its original bonus: %v", got)
				}
				stat.DayKey = Day(upgrade)
				wantBonus := 8.5 * float64(today.Percents[3]) / 100
				if got := DailyBonus(stat, float64(today.Percents[3]), state.BonusBalanceDay); math.Abs(got-wantBonus) > 1e-9 {
					t.Fatalf("balance day did not apply the new formula: got %v, want %v", got, wantBonus)
				}
				must(t, Initialize(db, upgrade.AddDate(0, 0, 3)))
				var count int64
				must(t, db.Model(&model.SpiritFireRules{}).Count(&count).Error)
				wantCount := int64(1)
				if !custom {
					wantCount++
				}
				if scheduled {
					wantCount++
				}
				if count != wantCount {
					t.Fatal("restart repeated upgrade", count)
				}
			})
		}
	}

}
