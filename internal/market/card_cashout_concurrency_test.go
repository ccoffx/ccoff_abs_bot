package market

import (
	"testing"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func TestBatchCodeCashoutRetriesStaleSQLiteSnapshot(t *testing.T) {
	setupCodeOwnershipTest(t)
	db := storage.DB
	if err := db.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(2)

	const invite, renew = "invite-batch-retry", "R30-renew-batch-retry"
	if err := storage.CreateInviteCodeRecord(db, invite); err != nil {
		t.Fatal(err)
	}
	if err := storage.CreateRenewCodeRecord(db, renew, 30); err != nil {
		t.Fatal(err)
	}
	quotes, err := InspectCodeCashoutBatch([]string{invite, renew}, 1)
	if err != nil {
		t.Fatal(err)
	}

	// A second connection commits after the cashout has read its snapshot.
	// SQLite rejects the first attempt to upgrade that stale snapshot to a write.
	const callback = "test:cashout_concurrent_write"
	var concurrentWrite error
	var inviteReads int
	if err := db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "invite_codes" {
			inviteReads++
			if inviteReads == 1 {
				concurrentWrite = db.Model(&model.User{}).Where("telegram_id = ?", 2).UpdateColumn("points", 1001).Error
			}
		}
	}); err != nil {
		t.Fatal(err)
	}

	points, cashoutErr := ExecuteCodeCashoutBatch(1, quotes)
	if concurrentWrite != nil {
		t.Fatal(concurrentWrite)
	}
	if cashoutErr != nil || points != 270 || inviteReads != 2 {
		t.Fatalf("batch cashout after concurrent write: points=%d, attempts=%d, err=%v", points, inviteReads, cashoutErr)
	}
	var wallet model.User
	if err := db.Where("telegram_id = ?", 1).First(&wallet).Error; err != nil || wallet.Points != 1270 {
		t.Fatalf("cashout wallet balance=%d, err=%v", wallet.Points, err)
	}
}
