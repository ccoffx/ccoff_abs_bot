package storage

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattn/go-sqlite3"
	cache "github.com/patrickmn/go-cache"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/textfmt"
)

const RedPacketClaimScopeWorldBossParticipant = "world_boss_participant"

// New Boss packets require final effective damage and completed settlement.
const RedPacketWorldBossEffectiveClaimVersion = 1

var DB *gorm.DB

var GoCacheInstance *cache.Cache

var sqliteWriteTransactionMu sync.Mutex

// RetrySQLiteTransaction restarts the full transaction with a fresh snapshot on lock contention.
// The callback must not perform side effects outside the transaction.
func RetrySQLiteTransaction(db *gorm.DB, fn func(*gorm.DB) error) error {
	return RetrySQLiteBusy(8, func() error { return runSQLiteWriteTransaction(db, fn) })
}

// RetrySQLiteBusy retries an operation on SQLite lock contention.
func RetrySQLiteBusy(attempts int, fn func() error) error {
	for attempt := 0; ; attempt++ {
		err := fn()
		var sqliteErr sqlite3.Error
		if err == nil || attempt+1 >= attempts || !errors.As(err, &sqliteErr) ||
			(sqliteErr.Code != sqlite3.ErrBusy && sqliteErr.Code != sqlite3.ErrLocked) {
			return err
		}
		time.Sleep(5 * time.Millisecond * time.Duration(1<<min(attempt, 4)))
	}
}

func runSQLiteWriteTransaction(db *gorm.DB, fn func(*gorm.DB) error) error {
	sqliteWriteTransactionMu.Lock()
	defer sqliteWriteTransactionMu.Unlock()
	return db.Transaction(fn)
}

func EnsureSQLiteDatabaseDir(dsn string) {
	dir := SqliteDatabaseDir(dsn)
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0750); err != nil {
		log.Fatalf("❌ 创建数据库目录失败: dir=%s err=%s", textfmt.FormatPlainValue(dir), textfmt.FormatPlainError(err))
	}
}

func SqliteDatabaseDir(dsn string) string {
	dbPath := strings.TrimSpace(dsn)
	if dbPath == "" || dbPath == ":memory:" {
		return ""
	}

	if idx := strings.Index(dbPath, "?"); idx >= 0 {
		dbPath = dbPath[:idx]
	}
	dbPath = strings.TrimPrefix(dbPath, "file:")
	if dbPath == "" || dbPath == ":memory:" || strings.HasPrefix(dbPath, "mode=memory") {
		return ""
	}

	dir := filepath.Dir(dbPath)
	if dir == "." || dir == "" {
		return ""
	}
	return dir
}

func CheckRateLimit(userID int64, action string, cooldown time.Duration) bool {
	if cooldown <= 0 {
		return true
	}
	key := strconv.FormatInt(userID, 10) + "_" + action
	if GoCacheInstance == nil {
		return false
	}
	// Add checks expiry and inserts under the cache's write lock. Separate
	// Get/Set calls let concurrent requests all pass the same cooldown.
	return GoCacheInstance.Add(key, struct{}{}, cooldown) == nil
}
