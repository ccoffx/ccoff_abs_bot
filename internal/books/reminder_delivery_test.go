package books

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func reminderTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "patrol.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, _ := db.DB()
	old := storage.DB
	storage.DB = db
	t.Cleanup(func() { storage.DB = old; conn.Close() })
	if err := db.AutoMigrate(&model.BookRequest{}, &model.BookRequestLog{}, &model.User{}, &model.PointTransaction{}, &model.AuditLog{}, &model.AutoDeleteMsg{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestReminderFailureAndDueSelection(t *testing.T) {
	db := reminderTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
			return
		}
		fmt.Fprint(w, `{"ok":false,"error_code":403,"description":"Forbidden"}`)
	}))
	defer srv.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("test", srv.URL+"/bot%s/%s", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := model.BookRequest{UserID: 1, Status: BookRequestStatusNeedInfo, LastActionAt: now.Add(-25 * time.Hour)}
	if err := db.Create(&req).Error; err != nil {
		t.Fatal(err)
	}
	patrolStaleNeedInfoBookRequests(bot, now)
	db.First(&req, req.ID)
	if req.RemindCount != 0 || req.RemindRetryAt == nil {
		t.Fatal("failed send consumed reminder or missing retry")
	}
	for i := 0; i < 21; i++ {
		row := model.BookRequest{UserID: int64(i + 2), AssigneeID: 42, Status: bookRequestStatusClaimed, LastActionAt: now.Add(-51 * time.Hour), RemindCount: 1}
		if i == 20 {
			row.RemindCount = 0
			row.LastActionAt = now.Add(-49 * time.Hour)
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	patrolStaleClaimedBookRequests(bot, now)
	var row model.BookRequest
	db.Last(&row)
	if row.RemindRetryAt == nil || row.RemindCount != 0 {
		t.Fatal("21st due ticket not attempted")
	}
}

func TestLegacyReminderTimestampAndStaleSnapshot(t *testing.T) {
	db := reminderTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	req := model.BookRequest{UserID: 1, Status: BookRequestStatusNeedInfo, LastActionAt: now.Add(-26 * time.Hour)}
	if err := db.Create(&req).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE book_requests SET last_action_at=datetime(last_action_at)").Error; err != nil {
		t.Fatal(err)
	}
	read := func() model.BookRequest {
		var r model.BookRequest
		if err := db.First(&r, req.ID).Error; err != nil {
			t.Fatal(err)
		}
		return r
	}
	req = read()
	deferReminder(req, now, nil)
	if read().RemindRetryAt == nil {
		t.Fatal("legacy retry not saved")
	}
	if err := markBookRequestReminded(req, now, "test"); err != nil {
		t.Fatal(err)
	}
	if r := read(); r.RemindCount != 1 || r.RemindRetryAt != nil {
		t.Fatal("legacy reminder not counted")
	}
	if err := db.Model(&model.BookRequest{}).Where("id = ?", req.ID).Updates(map[string]any{"remind_count": 0, "last_action_at": req.LastActionAt.Add(time.Nanosecond)}).Error; err != nil {
		t.Fatal(err)
	}
	deferReminder(req, now, nil)
	if err := markBookRequestReminded(req, now, "test"); err != nil {
		t.Fatal(err)
	}
	if r := read(); r.RemindCount != 0 || r.RemindRetryAt != nil {
		t.Fatal("stale snapshot overwrote newer action")
	}
}

func TestDueReminderFairOrdering(t *testing.T) {
	db := reminderTestDB(t)
	now := time.Now()
	for i := 0; i < 21; i++ {
		r := model.BookRequest{UserID: int64(i + 1), Status: bookRequestStatusClaimed, AssigneeID: 1, LastActionAt: now.Add(-50 * time.Hour)}
		if i == 0 {
			r.LastActionAt = now.Add(-70 * time.Hour)
			retry := now.Add(-4 * time.Hour)
			r.RemindRetryAt = &retry
		}
		if i == 1 {
			r.LastActionAt = now.Add(-58 * time.Hour)
		}
		if err := db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}
	var rows []model.BookRequest
	if err := dueReminders(db, now, bookRequestStatusClaimed, 48*time.Hour, 2).Limit(20).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 20 || rows[0].UserID != 2 || rows[1].UserID != 1 {
		t.Fatal("reminders must be ordered by effective deadline before LIMIT")
	}
}

func TestUnixReminderDeadlines(t *testing.T) {
	db := reminderTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	req := model.BookRequest{UserID: 1, Status: bookRequestStatusPending, LastActionAt: now.Add(-26 * time.Hour)}
	if err := db.Create(&req).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE book_requests SET last_action_at=?, remind_retry_at=?", req.LastActionAt.Unix(), now.UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	for _, delta := range []time.Duration{-time.Minute, 0} {
		var rows []model.BookRequest
		if err := dueReminders(db, now.Add(delta), req.Status, 24*time.Hour, 2).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if delta < 0 {
			if len(rows) != 0 {
				t.Fatal("early retry")
			}
			continue
		}
		if len(rows) != 1 {
			t.Fatal("missed retry")
		}
		if err := markBookRequestReminded(rows[0], now, "test"); err != nil {
			t.Fatal(err)
		}
		if err := db.First(&req, req.ID).Error; err != nil || req.RemindCount != 1 {
			t.Fatal(err, req.RemindCount)
		}
	}
}
