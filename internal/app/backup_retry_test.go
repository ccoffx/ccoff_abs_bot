package app

import (
	"path/filepath"
	"testing"
	"time"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestAutoBackupRetryStateRollsOverAtomically(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "retry.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	oldDB, oldConfig := storage.DB, config.AppConfig
	storage.DB = db
	// No encryption key: the attempted backup stops before any file or network I/O.
	config.AppConfig = &config.Config{BackupGroupID: -100}
	t.Cleanup(func() { storage.DB, config.AppConfig = oldDB, oldConfig; _ = conn.Close() })
	if err := db.AutoMigrate(&model.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE UNIQUE INDEX test_key ON system_configs(key) WHERE deleted_at IS NULL").Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 3, 0, 0, 0, storage.DailyOperationsLocation)
	yesterday := now.Add(-24 * time.Hour)
	if err := storage.SetSystemConfigStringChecked(storage.AutoBackupLastAttemptAtKey, yesterday.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if err := storage.SetSystemConfigStringChecked(storage.AutoBackupRetryCountKey, "5"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER fail_retry BEFORE UPDATE ON system_configs WHEN NEW.key='auto_backup_retry_count' BEGIN SELECT RAISE(ABORT,'write failed'); END`).Error; err != nil {
		t.Fatal(err)
	}
	runAutoBackupIfNeeded(nil, now)
	today := storage.DailyOperationsDateKey(now)
	if n, err := getTodayAutoBackupRetryCountChecked(today); err != nil || n != 0 {
		t.Fatal("inherited yesterday's retry count", n, err)
	}
	if err := db.Exec("DROP TRIGGER fail_retry").Error; err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ minutes, want int }{{0, 1}, {4, 1}, {5, 2}, {19, 2}, {20, 3}} {
		runAutoBackupIfNeeded(nil, now.Add(time.Duration(step.minutes)*time.Minute))
		if n, err := getTodayAutoBackupRetryCountChecked(today); err != nil || n != step.want {
			t.Fatal(step, n, err)
		}
	}
}
