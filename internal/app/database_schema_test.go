package app

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/backup"
	configpkg "ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/market"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
)

func TestDatabaseFreshStartAndRestart(t *testing.T) {
	if os.Getenv("SCHEMA_TEST_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestDatabaseFreshStartAndRestart$")
		cmd.Env = append(os.Environ(), "SCHEMA_TEST_CHILD=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("database bootstrap failed: %v\n%s", err, output)
		}
		return
	}
	configpkg.AppConfig = &configpkg.Config{NoticeGroupID: -100, DbURL: filepath.Join(t.TempDir(), "fresh.db"), DatabaseMaxOpenConns: 2, DatabaseMaxIdleConns: 2, DatabaseBusyTimeoutMS: 1000, SecurityPepper: strings.Repeat("s", 64)}
	InitDB()
	assertSQLiteConnectionSettings(t)
	assertCurrentDatabaseIndexes(t)
	for table, column := range map[string]string{"lottery_activities": "join_keyword", "join_verifications": "private_entry", "users": "whitelist_expire"} {
		if storage.DB.Migrator().HasColumn(table, column) {
			t.Fatalf("unused column %s.%s was created", table, column)
		}
	}
	if err := storage.DB.Create(&model.User{TelegramID: 1, Username: "player", Points: 50}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.Cultivation{UserID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Exec("UPDATE cultivations SET sect_listening_settled_hours = NULL WHERE user_id = ?", 1).Error; err == nil {
		t.Fatal("listening contribution cursor accepts NULL")
	}
	if err := storage.DB.Model(&model.BreakthroughConfig{}).Where("from_major_realm = ?", 4).Update("guarantee_fail_count", 7).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.SystemConfig{Key: "test", Value: "preserved"}).Error; err != nil {
		t.Fatal(err)
	}
	pending := model.User{TelegramID: 2, Username: "pending-lifecycle", AbsUserID: "pending-abs"}
	if err := storage.DB.Create(&pending).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.AccountLifecycleClaim{UserRowID: pending.ID, Kind: "delete", ActorID: 1, AuditAction: "FORCE_DELETE_USER", AuditDetail: "confirmed deletion"}).Error; err != nil {
		t.Fatal(err)
	}
	assertLifecycleGuard := func() {
		t.Helper()
		for _, updates := range []map[string]interface{}{
			{"expire_at": time.Now().AddDate(0, 0, 30)}, {"is_whitelist": true}, {"telegram_id": 3}, {"is_suspended": true}, {"admin_suspended": true}, {"role": "super_admin"},
		} {
			if err := storage.DB.Model(&pending).Updates(updates).Error; err == nil {
				t.Fatalf("pending lifecycle permits account mutation: %v", updates)
			}
		}
		if err := storage.DB.Unscoped().Delete(&pending).Error; err == nil {
			t.Fatal("pending lifecycle permits competing deletion")
		}
		if err := storage.DB.Model(&pending).UpdateColumn("points", 1).Error; err != nil {
			t.Fatalf("guard blocked unrelated wallet change: %v", err)
		}
	}
	assertLifecycleGuard()
	if err := storage.DB.Create(&model.OrphanAccountDeletion{AbsUserID: "deleted-orphan", ActorID: 1, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	assertOrphanGuard := func() {
		t.Helper()
		if err := storage.DB.Create(&model.User{TelegramID: 30, Username: "stale-orphan-login", AbsUserID: "deleted-orphan"}).Error; err == nil {
			t.Fatal("deleted ABS identity permits a stale binding")
		}
	}
	assertOrphanGuard()
	encryptedReceipt, err := security.EncryptSecretReceipt("blind-box-result", "persisted-box", "saved-card")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.BlindBoxReceipt{ID: "persisted-box", UserID: 1, ReplyEncrypted: encryptedReceipt}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.BlindBoxReceipt{ID: "duplicate-pending-box", UserID: 1, ReplyEncrypted: encryptedReceipt}).Error; err == nil {
		t.Fatal("multiple pending blind boxes accepted")
	}
	if err := storage.DB.Create(&model.SystemConfig{Key: "test", Value: "duplicate"}).Error; err == nil {
		t.Error("configuration key uniqueness is missing")
	}
	if err := storage.DB.Create(&model.Inventory{UserID: 1, ItemName: "回气丹", Quantity: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.Inventory{UserID: 1, ItemName: "回气丹", Quantity: 3}).Error; err == nil {
		t.Error("inventory uniqueness is missing")
	}
	if err := storage.DB.Where("user_id = ? AND item_name = ?", 1, "回气丹").Delete(&model.Inventory{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.Inventory{UserID: 1, ItemName: "回气丹", Quantity: 4}).Error; err != nil {
		t.Fatalf("soft deletion blocks replacement inventory: %v", err)
	}
	pendingEntry := model.ActivityEntryRequest{Kind: "boss", EventID: "pending-entry", UserID: 1, AbsUserID: "entry-abs", Status: "pending", DeadlineAt: time.Now().Add(time.Minute)}
	if err := storage.DB.Create(&pendingEntry).Error; err != nil {
		t.Fatal(err)
	}
	duplicateEntry := pendingEntry
	duplicateEntry.ID = 0
	if err := storage.DB.Create(&duplicateEntry).Error; err == nil {
		t.Fatal("duplicate durable activity entry accepted")
	}
	connection, err := storage.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	InitDB()
	assertCurrentDatabaseIndexes(t)
	var resumedEntry model.ActivityEntryRequest
	if err := storage.DB.First(&resumedEntry, pendingEntry.ID).Error; err != nil || resumedEntry.Status != "pending" || resumedEntry.Generation != 1 || !resumedEntry.DeadlineAt.Equal(pendingEntry.DeadlineAt) {
		t.Fatalf("restart lost pending activity entry: %+v %v", resumedEntry, err)
	}
	assertLifecycleGuard()
	assertOrphanGuard()
	var receipt model.BlindBoxReceipt
	if err := storage.DB.First(&receipt, "id = ?", "persisted-box").Error; err != nil || receipt.DeliveredAt != nil {
		t.Fatalf("restart lost undelivered blind box: %+v %v", receipt, err)
	}
	if plain, err := security.DecryptSecretReceipt("blind-box-result", receipt.ID, receipt.ReplyEncrypted); err != nil || plain != "saved-card" {
		t.Fatalf("restart lost decryptable reward: %q %v", plain, err)
	}
	var claim model.AccountLifecycleClaim
	if err := storage.DB.First(&claim, "user_row_id = ?", pending.ID).Error; err != nil || claim.Kind != "delete" || claim.ActorID != 1 || claim.AuditAction != "FORCE_DELETE_USER" || claim.AuditDetail != "confirmed deletion" {
		t.Fatalf("restart lost pending lifecycle claim: %+v %v", claim, err)
	}
	var user model.User
	var config model.SystemConfig
	var breakthrough model.BreakthroughConfig
	if err := storage.DB.First(&user, "telegram_id = ?", 1).Error; err != nil || user.Points != 50 {
		t.Fatalf("restart changed player balance: %+v, %v", user, err)
	}
	if err := storage.DB.First(&config, "key = ?", "test").Error; err != nil || config.Value != "preserved" {
		t.Fatalf("restart changed configuration: %+v, %v", config, err)
	}
	if err := storage.DB.First(&breakthrough, "from_major_realm = ?", 4).Error; err != nil || breakthrough.GuaranteeFailCount != 7 {
		t.Fatalf("restart overwrote custom breakthrough rules: %+v, %v", breakthrough, err)
	}
	var quantity int
	if err := storage.DB.Model(&model.Inventory{}).Select("quantity").Where("user_id = ? AND item_name = ?", 1, "回气丹").Scan(&quantity).Error; err != nil || quantity != 4 {
		t.Fatalf("restart changed inventory: %d, %v", quantity, err)
	}
}

func assertSQLiteConnectionSettings(t *testing.T) {
	t.Helper()
	db, err := storage.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	first, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	for _, conn := range []*sql.Conn{first, second} {
		var timeout, synchronous int
		var journal string
		if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&timeout); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
			t.Fatal(err)
		}
		if timeout != 1000 || synchronous != 1 || journal != "wal" {
			t.Fatalf("SQLite connection settings differ: timeout=%d synchronous=%d journal=%s", timeout, synchronous, journal)
		}
	}
}

func assertCurrentDatabaseIndexes(t *testing.T) {
	t.Helper()
	namePattern := regexp.MustCompile(`INDEX IF NOT EXISTS (\w+)`)
	normalize := func(sql string) string {
		sql = strings.ToLower(sql)
		sql = strings.ReplaceAll(sql, "if not exists ", "")
		sql = strings.NewReplacer("`", "", "\"", "", ";", "").Replace(sql)
		return strings.Join(strings.Fields(sql), " ")
	}
	for _, expected := range storage.DatabaseIndexes {
		name := namePattern.FindStringSubmatch(expected)[1]
		var actual string
		if err := storage.DB.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&actual).Error; err != nil {
			t.Fatal(err)
		}
		if normalize(actual) != normalize(expected) {
			t.Errorf("index %s has wrong definition: %s; expected %s", name, actual, expected)
		}
	}
}

func TestSensitiveTokenRequiresHash(t *testing.T) {
	previous := configpkg.AppConfig
	configpkg.AppConfig = &configpkg.Config{SecurityPepper: strings.Repeat("s", 64)}
	t.Cleanup(func() { configpkg.AppConfig = previous })
	hashed := security.HashSensitiveToken("secret")
	if !security.VerifySensitiveToken("secret", hashed) || security.VerifySensitiveToken("wrong", hashed) || security.VerifySensitiveToken("secret", "secret") {
		t.Fatal("security token validation accepts an invalid representation")
	}
}

func TestSecretRealmConfiguredValuesSurviveNormalization(t *testing.T) {
	cfg := game.DefaultSectSecretRealmConfig()
	profile := &cfg.Profiles[0]
	profile.MaxRewardPoints = 8
	profile.BaseCost = 80
	profile.CostPerLevel = 20
	profile.MinDeltaHours = 0.2
	game.NormalizeSectSecretRealmProfile(profile)
	if profile.MaxRewardPoints != 8 || profile.BaseCost != 80 || profile.CostPerLevel != 20 || profile.MinDeltaHours != 0.2 {
		t.Fatal("normalization silently overwrites configured reward values")
	}
}

func TestBackupRoundTrip(t *testing.T) {
	payload := []byte("SQLite test payload")
	compressed, err := backup.GzipCompressBytes(payload)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := backup.EncryptBackupData(compressed, "test backup key")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := backup.DecryptBackupData(encrypted, "test backup key")
	if err != nil || string(decoded) != string(payload) {
		t.Fatalf("backup round trip failed: %q, %v", decoded, err)
	}
	encrypted[len(encrypted)-1] ^= 1
	if _, err := backup.DecryptBackupData(encrypted, "test backup key"); err == nil {
		t.Fatal("backup accepts corrupted ciphertext")
	}
}

func TestSecretRealmRawDeltaStartsAtZero(t *testing.T) {
	now := time.Now()
	detail := game.CalculateSectSecretRealmRawDeltaDetail(0, 1200, now.Add(-20*time.Minute), now.Add(-time.Hour), now.Add(time.Hour), now)
	if detail.DeltaSeconds != 1200 {
		t.Fatalf("zero raw baseline lost new listening time: %+v", detail)
	}
}

func TestSecretRealmMultiplierCommand(t *testing.T) {
	setupTreasureTestDB(t)
	if err := storage.DB.AutoMigrate(&model.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	if _, err := game.ExecuteSectSecretRealmAdminWriteCommand(1, "设置秘境倍率 普通 2 130 145", "测试配置变更"); err != nil {
		t.Fatal(err)
	}
	cfg, err := game.LoadSectSecretRealmConfigChecked()
	if err != nil {
		t.Fatal(err)
	}
	profile, ok := cfg.Profile(game.SectSecretRealmProfileNormal)
	if !ok {
		t.Fatal("missing normal profile")
	}
	multiplier := game.SectSecretRealmRewardMultiplierForProfile(2, profile)
	if multiplier.ContributionPercent != 130 || multiplier.PrestigePercent != 145 {
		t.Fatalf("wrong multiplier persisted: %+v", multiplier)
	}
	if _, err := game.ExecuteSectSecretRealmAdminWriteCommand(1, "设置秘境倍率 普通 2 100 130 145", "测试配置变更"); err == nil {
		t.Fatal("unexpected parameter accepted")
	}
}

func TestMarketplaceUsesRecordedOrderAmounts(t *testing.T) {
	// Quantity is the count of inventory units per delivered bundle, not the number of paid bundles.
	purchase := model.MarketplacePurchase{Price: 99, Quantity: 10, GrossAmount: 3, FeeAmount: 3, SellerAmount: 0}
	if got := market.MarketplacePurchaseGrossAmount(purchase); got != 3 {
		t.Fatalf("order total recalculated from item count: %d", got)
	}
	if got := market.MarketplacePurchaseSellerAmount(purchase, 3); got != 0 {
		t.Fatalf("zero recorded seller proceeds changed: %d", got)
	}
	purchase.GrossAmount = 0
	if got := market.MarketplacePurchaseGrossAmount(purchase); got != 0 {
		t.Fatalf("missing recorded amount guessed from item count: %d", got)
	}
	if _, err := market.MarketplaceListingTypeForPurchase(""); err == nil {
		t.Fatal("missing listing type accepted")
	}
	if !market.MarketplaceListingExpired(model.MarketplaceListing{}, time.Now()) {
		t.Fatal("missing expiry permits trading")
	}
}
