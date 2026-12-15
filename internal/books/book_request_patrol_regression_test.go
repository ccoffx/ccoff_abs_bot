package books

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestStaleNeedInfoSnapshotCannotCancelRefreshedRequest(t *testing.T) {
	for _, format := range []string{"datetime", "unix", "milliseconds"} {
		t.Run(format, func(t *testing.T) { checkNeedInfoTimeout(t, format) })
	}
}

func checkNeedInfoTimeout(t *testing.T, format string) {
	db := reminderTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":1,"type":"private"}}}`)
	}))
	defer srv.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("test", srv.URL+"/bot%s/%s", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.Create(&model.User{TelegramID: 1, Username: "reader", Points: 50}).Error; err != nil {
		t.Fatal(err)
	}
	request := model.BookRequest{UserID: 1, Status: BookRequestStatusNeedInfo, LastActionAt: now.Add(-49 * time.Hour), CostPaid: 20}
	if err := db.Create(&request).Error; err != nil {
		t.Fatal(err)
	}
	// The patrol snapshot predates a new request for information by the admin.
	if err := db.Model(&request).Update("last_action_at", now).Error; err != nil {
		t.Fatal(err)
	}
	autoCancelStaleNeedInfoBookRequest(bot, request, now)
	if err := db.First(&request, request.ID).Error; err != nil || request.Status != BookRequestStatusNeedInfo {
		t.Fatalf("fresh request cancelled by stale snapshot: %+v %v", request, err)
	}
	var logs int64
	db.Model(&model.BookRequestLog{}).Count(&logs)
	if logs != 0 {
		t.Fatal("stale cancellation wrote a refund/action log")
	}
	var user model.User
	if err := db.First(&user, "telegram_id = ?", 1).Error; err != nil || user.Points != 50 {
		t.Fatalf("fresh request was refunded: %+v %v", user, err)
	}
	// A genuinely stale request still completes the normal timeout path.
	stale := now.Add(-49 * time.Hour)
	var value any = stale
	switch format {
	case "unix":
		value = stale.Unix()
	case "milliseconds":
		value = stale.UnixMilli()
	}
	if err := db.Model(&request).Update("last_action_at", value).Error; err != nil {
		t.Fatal(err)
	}
	patrolStaleNeedInfoBookRequests(bot, now)
	if err := db.First(&request, request.ID).Error; err != nil || request.Status != BookRequestStatusCancelled {
		t.Fatalf("genuine timeout was not cancelled: %+v %v", request, err)
	}
	if err := db.First(&user, "telegram_id = ?", 1).Error; err != nil || user.Points != 70 {
		t.Fatalf("genuine timeout was not refunded: %+v %v", user, err)
	}
}
