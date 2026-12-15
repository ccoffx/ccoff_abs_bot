package announcements

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type apiCapture struct {
	mu                     sync.Mutex
	sends                  map[string]int
	texts                  map[string]string
	edits                  int
	pins                   int
	failChannel, failGroup int
	postAllowed            bool
	channelKind            string
	linkedChatID           int64
	channelResponse        string
	reminderResponse       string
	editText               string
	onGetChat              func()
}

func announcementFixture(t *testing.T) (*tgbotapi.BotAPI, *apiCapture) {
	t.Helper()
	oldDB, oldConfig := storage.DB, config.AppConfig
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "announcements.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err = db.AutoMigrate(&model.AnnouncementDelivery{}, &model.AuditLog{}, &model.User{}, &model.AutoDeleteMsg{}, &model.LotteryActivity{}); err != nil {
		t.Fatal(err)
	}
	storage.DB = db
	config.AppConfig = &config.Config{AnnouncementChannelID: -100200, NoticeGroupID: -100300, AdminIDs: map[int64]bool{1: true}}
	t.Cleanup(func() { storage.DB = oldDB; config.AppConfig = oldConfig; _ = conn.Close() })
	cap := &apiCapture{sends: map[string]int{}, texts: map[string]string{}, postAllowed: true, channelKind: "channel"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		id := r.Form.Get("chat_id")
		cap.mu.Lock()
		defer cap.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if method == "getMe" {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test","username":"test_bot"}}`)
			return
		}
		result := any(true)
		switch method {
		case "getChat":
			if cap.onGetChat != nil {
				cap.onGetChat()
				cap.onGetChat = nil
			}
			result = map[string]any{"id": -100200, "type": cap.channelKind, "username": "public_channel", "linked_chat_id": cap.linkedChatID}
		case "getChatMember":
			result = map[string]any{"status": "administrator", "can_post_messages": cap.postAllowed}
		case "sendMessage":
			cap.sends[id]++
			cap.texts[id] = r.Form.Get("text")
			fail := 0
			if id == "-100200" {
				fail = cap.failChannel
				cap.failChannel = 0
				if cap.channelResponse != "" {
					fmt.Fprint(w, cap.channelResponse)
					return
				}
			}
			if id == "-100300" {
				fail = cap.failGroup
				cap.failGroup = 0
				if cap.reminderResponse != "" {
					fmt.Fprint(w, cap.reminderResponse)
					return
				}
			}
			if fail != 0 {
				fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"simulated send failure"}`, fail)
				return
			}
			chatID, _ := strconv.ParseInt(id, 10, 64)
			result = map[string]any{"message_id": cap.sends[id], "chat": map[string]any{"id": chatID, "type": "channel"}}
		case "editMessageText":
			var markup struct {
				InlineKeyboard [][]tgbotapi.InlineKeyboardButton `json:"inline_keyboard"`
			}
			if err := json.Unmarshal([]byte(r.Form.Get("reply_markup")), &markup); err != nil || markup.InlineKeyboard == nil {
				t.Errorf("Telegram rejects a null keyboard: %s", r.Form.Get("reply_markup"))
				fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"field inline_keyboard must be of type Array"}`)
				return
			}
			cap.edits++
			cap.editText = r.Form.Get("text")
			result = map[string]any{"message_id": 1, "chat": map[string]any{"id": -100200, "type": "channel"}}
		case "pinChatMessage":
			cap.pins++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return bot, cap
}
func queueTest(t *testing.T, key string, reminder bool) model.AnnouncementDelivery {
	t.Helper()
	g := int64(0)
	if reminder {
		g = -100300
	}
	d := model.AnnouncementDelivery{Key: key, Kind: "service", TargetChatID: -100200, ReminderGroupID: g, ActorID: 1, Text: "📣 测试公告\n公开内容"}
	if err := Queue(storage.DB, d); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Where("key = ?", key).First(&d).Error; err != nil {
		t.Fatal(err)
	}
	return d
}
func loadDelivery(t *testing.T, id uint) model.AnnouncementDelivery {
	t.Helper()
	var d model.AnnouncementDelivery
	if err := storage.DB.First(&d, id).Error; err != nil {
		t.Fatal(err)
	}
	return d
}
func TestChannelValidationAndLinks(t *testing.T) {
	bot, c := announcementFixture(t)
	if err := Validate(bot); err != nil {
		t.Fatal(err)
	}
	c.postAllowed = false
	if Validate(bot) == nil {
		t.Fatal("missing post permission accepted")
	}
	c.postAllowed = true
	c.channelKind = "supergroup"
	if Validate(bot) == nil {
		t.Fatal("group accepted as announcement channel")
	}
	if got := MessageLink(-100123456, "", 12); got != "https://t.me/c/123456/12" {
		t.Fatal(got)
	}
	if got := MessageLink(-100123456, "public", 12); got != "https://t.me/public/12" {
		t.Fatal(got)
	}
}
func TestPublishAndReminderPersistIndependently(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "service:test", true)
	c.failGroup = 400
	Dispatch(bot, nil)
	r := loadDelivery(t, d.ID)
	if r.State != "sent" || r.MessageID == 0 || r.ReminderState != "failed" {
		t.Fatalf("bad states: %+v", r)
	}
	if c.sends["-100200"] != 1 || c.sends["-100300"] != 1 {
		t.Fatal("publication/reminder missing")
	}
	if err := Resolve(bot, d.ID, "频道提醒重试", 0, 1); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	r = loadDelivery(t, d.ID)
	if r.ReminderState != "sent" || c.sends["-100200"] != 1 || c.sends["-100300"] != 2 {
		t.Fatal("reminder retry duplicated main post")
	}
	if !strings.Contains(c.texts["-100300"], "https://t.me/public_channel/1") {
		t.Fatal("group reminder lacks channel message link")
	}
	if err := Queue(storage.DB, model.AnnouncementDelivery{Key: d.Key, TargetChatID: -100999, Text: "changed"}); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if c.sends["-100200"] != 1 || loadDelivery(t, d.ID).TargetChatID != -100200 {
		t.Fatal("queue replay changed destination or duplicated post")
	}
}

func TestLinkedDiscussionGroupDoesNotReceiveDuplicateReminder(t *testing.T) {
	for _, linked := range []int64{-100300, -100400} {
		t.Run(strconv.FormatInt(linked, 10), func(t *testing.T) {
			bot, c := announcementFixture(t)
			c.linkedChatID = linked
			d := queueTest(t, "linked:discussion", true)
			Dispatch(bot, nil)
			Dispatch(bot, nil)
			r := loadDelivery(t, d.ID)
			if r.State != "sent" || c.sends["-100200"] != 1 {
				t.Fatal("channel publication missing or duplicated")
			}
			if linked == -100300 {
				if r.ReminderState != "linked" || r.ReminderMessageID != 0 || c.sends["-100300"] != 0 {
					t.Fatalf("linked group received an extra reminder: %+v", r)
				}
			} else if r.ReminderState != "sent" || c.sends["-100300"] != 1 {
				t.Fatal("unlinked target group lost its reminder")
			}
		})
	}
}
func TestUncertainSendRequiresExplicitResolution(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "uncertain", true)
	c.failChannel = 502
	Dispatch(bot, nil)
	r := loadDelivery(t, d.ID)
	if r.State != "uncertain" || c.sends["-100300"] != 0 {
		t.Fatalf("unknown send must stop: %+v", r)
	}
	Dispatch(bot, nil)
	if c.sends["-100200"] != 1 {
		t.Fatal("unknown send retried")
	}
	if err := Resolve(bot, d.ID, "频道公告重试", 0, 1); err == nil {
		t.Fatal("uncertain send bypassed manual absence check")
	}
	if err := Resolve(bot, d.ID, "频道公告已发", 22, 1); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	r = loadDelivery(t, d.ID)
	if r.State != "sent" || r.MessageID != 22 || c.sends["-100200"] != 1 || c.sends["-100300"] != 1 {
		t.Fatal("manual confirmation should only release reminder")
	}
}
func TestRestartConvertsSendsToUncertainAndRetriesEdits(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "restart", false)
	if err := storage.DB.Model(&d).Update("state", "sending").Error; err != nil {
		t.Fatal(err)
	}
	if err := Recover(storage.DB); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if loadDelivery(t, d.ID).State != "uncertain" || c.sends["-100200"] != 0 {
		t.Fatal("restarted send must not repeat")
	}
	if err := Resolve(bot, d.ID, "频道公告未发", 0, 1); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if err := QueueEdit(storage.DB, "restart:edit", d.Key, "service_edit", "新状态", 1, false); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.AnnouncementDelivery{}).Where("key = ?", "restart:edit").Update("state", "sending").Error; err != nil {
		t.Fatal(err)
	}
	if err := Recover(storage.DB); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if c.sends["-100200"] != 1 || c.edits != 1 {
		t.Fatal("edit recovery must edit, not publish again")
	}
}
func TestDefiniteFailureRetryAndExhaustedRowsDoNotStarveQueue(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "retry", false)
	c.failChannel = 400
	Dispatch(bot, nil)
	if loadDelivery(t, d.ID).State != "failed" {
		t.Fatal("definite API rejection must be retryable")
	}
	if err := Resolve(bot, d.ID, "频道公告重试", 0, 1); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if loadDelivery(t, d.ID).State != "sent" || c.sends["-100200"] != 2 {
		t.Fatal("confirmed failure did not retry")
	}
	for i := 0; i < 35; i++ {
		d := queueTest(t, fmt.Sprintf("exhausted:%d", i), false)
		storage.DB.Model(&d).Updates(map[string]any{"state": "failed", "attempts": 3, "retry_at": time.Time{}})
	}
	fresh := queueTest(t, "fresh", false)
	Dispatch(bot, nil)
	if loadDelivery(t, fresh.ID).State != "sent" {
		t.Fatal("exhausted deliveries starved new announcement")
	}
}

func TestSentButAuditFinalizationFailedDoesNotRepublish(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "finalization", true)
	if err := storage.DB.Exec(`CREATE TRIGGER fail_announcement_sent BEFORE INSERT ON audit_logs WHEN NEW.action = 'CHANNEL_ANNOUNCEMENT_SENT' BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`).Error; err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	r := loadDelivery(t, d.ID)
	if r.State != "uncertain" || r.MessageID != 1 || c.sends["-100300"] != 0 {
		t.Fatal("sent-but-unrecorded post must stop before reminder")
	}
	Dispatch(bot, nil)
	if c.sends["-100200"] != 1 {
		t.Fatal("finalization failure duplicated publication")
	}
	if err := storage.DB.Exec("DROP TRIGGER fail_announcement_sent").Error; err != nil {
		t.Fatal(err)
	}
	if err := Resolve(bot, d.ID, "频道公告已发", 1, 1); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if c.sends["-100200"] != 1 || c.sends["-100300"] != 1 {
		t.Fatal("recovery republished content")
	}
}

func TestMarkupPersistenceFailureRetriesBeforeSending(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "registration:markup-failure", false)
	if err := storage.DB.Model(&d).Update("kind", "registration_open").Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Exec(`CREATE TRIGGER fail_announcement_markup BEFORE UPDATE OF markup_json ON announcement_deliveries BEGIN SELECT RAISE(ABORT, 'markup unavailable'); END`).Error; err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	r := loadDelivery(t, d.ID)
	if r.State != "failed" || r.Attempts != 1 || c.sends["-100200"] != 0 {
		t.Fatalf("unsent announcement must remain safely retryable: %+v sends=%d", r, c.sends["-100200"])
	}
	if err := storage.DB.Exec("DROP TRIGGER fail_announcement_markup").Error; err != nil {
		t.Fatal(err)
	}
	if err := Resolve(bot, d.ID, "频道公告重试", 0, 1); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	Dispatch(bot, nil)
	r = loadDelivery(t, d.ID)
	if r.State != "sent" || r.MessageID == 0 || r.MarkupJSON == "" || c.sends["-100200"] != 1 {
		t.Fatalf("retry must publish exactly once with its button: %+v sends=%d", r, c.sends["-100200"])
	}
}

func TestResolveAuditFailureRollsBackState(t *testing.T) {
	for _, tc := range []struct {
		action, state, reminder string
		message                 int
	}{
		{"频道公告已发", "uncertain", "pending", 41},
		{"频道公告未发", "uncertain", "pending", 0},
		{"频道公告重试", "failed", "pending", 0},
		{"频道提醒已发", "sent", "uncertain", 0},
		{"频道提醒重试", "sent", "failed", 0},
	} {
		t.Run(tc.action, func(t *testing.T) {
			bot, c := announcementFixture(t)
			d := queueTest(t, "resolve:audit-failure", true)
			if err := storage.DB.Model(&d).Updates(map[string]any{"state": tc.state, "reminder_state": tc.reminder, "attempts": 3, "reminder_attempts": 3, "retry_at": time.Now().Add(time.Hour), "last_error": "original error"}).Error; err != nil {
				t.Fatal(err)
			}
			before := loadDelivery(t, d.ID)
			if err := storage.DB.Exec(`CREATE TRIGGER fail_resolve_audit BEFORE INSERT ON audit_logs WHEN NEW.action = 'CHANNEL_ANNOUNCEMENT_RESOLVE' BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`).Error; err != nil {
				t.Fatal(err)
			}
			if err := Resolve(bot, d.ID, tc.action, tc.message, 1); err == nil {
				t.Fatal("missing audit must reject the operation")
			}
			after := loadDelivery(t, d.ID)
			if after.State != before.State || after.ReminderState != before.ReminderState || after.Attempts != before.Attempts || after.ReminderAttempts != before.ReminderAttempts || after.MessageID != before.MessageID || !after.RetryAt.Equal(before.RetryAt) || after.LastError != before.LastError {
				t.Fatalf("audit failure changed delivery state: before=%+v after=%+v", before, after)
			}
			var audits int64
			if err := storage.DB.Model(&model.AuditLog{}).Count(&audits).Error; err != nil {
				t.Fatal(err)
			}
			if audits != 0 || c.sends["-100200"] != 0 || c.sends["-100300"] != 0 || c.pins != 0 {
				t.Fatal("rolled back resolution leaked an audit or external action")
			}
		})
	}
}

func TestResolvePinsOnlyAfterAuditCommit(t *testing.T) {
	bot, c := announcementFixture(t)
	activity := model.LotteryActivity{Title: "test", Mode: "count", CreatedByID: 1}
	if err := storage.DB.Create(&activity).Error; err != nil {
		t.Fatal(err)
	}
	d := queueTest(t, fmt.Sprintf("lottery:%d:intro", activity.ID), false)
	if err := storage.DB.Model(&d).Updates(map[string]any{"state": "uncertain", "kind": "lottery_intro"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Exec(`CREATE TRIGGER fail_resolve_audit BEFORE INSERT ON audit_logs WHEN NEW.action = 'CHANNEL_ANNOUNCEMENT_RESOLVE' BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := Resolve(bot, d.ID, "频道公告已发", 41, 1); err == nil {
		t.Fatal("missing audit must reject finalization")
	}
	if err := storage.DB.First(&activity, activity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if activity.IntroMessageID != 0 || activity.IntroPinned || c.pins != 0 {
		t.Fatal("failed manual audit finalized or pinned the lottery announcement")
	}
	if err := storage.DB.Exec("DROP TRIGGER fail_resolve_audit").Error; err != nil {
		t.Fatal(err)
	}
	if err := Resolve(bot, d.ID, "频道公告已发", 41, 1); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.First(&activity, activity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if activity.IntroMessageID != 41 || !activity.IntroPinned || c.pins != 1 || loadDelivery(t, d.ID).State != "sent" {
		t.Fatal("committed resolution did not finalize and pin the announcement")
	}
}

func TestEditsWaitingForUnknownParentsDoNotStarveNewPosts(t *testing.T) {
	bot, c := announcementFixture(t)
	for i := 0; i < 35; i++ {
		d := queueTest(t, fmt.Sprintf("unknown-parent:%d", i), false)
		if err := storage.DB.Model(&d).Update("state", "uncertain").Error; err != nil {
			t.Fatal(err)
		}
		if err := QueueEdit(storage.DB, d.Key+":edit", d.Key, "edit", "updated", 1, false); err != nil {
			t.Fatal(err)
		}
	}
	fresh := queueTest(t, "ready", false)
	Dispatch(bot, nil)
	if loadDelivery(t, fresh.ID).State != "sent" || c.sends["-100200"] != 1 {
		t.Fatal("waiting edits blocked a ready post")
	}
}

func TestInterruptedFinalEditIsDispatchable(t *testing.T) {
	for _, state := range []string{"sending", "pending"} {
		t.Run(state, func(t *testing.T) {
			bot, c := announcementFixture(t)
			root := queueTest(t, "root", false)
			Dispatch(bot, nil)
			if err := QueueEdit(storage.DB, "final", root.Key, "service_edit", "final", 1, false); err != nil {
				t.Fatal(err)
			}
			if err := storage.DB.Model(&model.AnnouncementDelivery{}).Where("key = ?", "final").Updates(map[string]any{"state": state, "attempts": 3}).Error; err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := Recover(storage.DB); err != nil {
					t.Fatal(err)
				}
			}
			Dispatch(bot, nil)
			Dispatch(bot, nil)
			var edit model.AnnouncementDelivery
			if err := storage.DB.Where("key = ?", "final").First(&edit).Error; err != nil {
				t.Fatal(err)
			}
			if edit.State != "sent" || c.edits != 1 || c.sends["-100200"] != 1 {
				t.Fatal("stranded edit", edit.State, edit.Attempts, c.edits)
			}
		})
	}
}
func TestObsoleteLotteryIntrosCannotBlockQueue(t *testing.T) {
	bot, c := announcementFixture(t)
	for i := 1; i <= 30; i++ {
		if err := Queue(storage.DB, model.AnnouncementDelivery{Key: fmt.Sprintf("lottery:%d:intro", i), Kind: "lottery_intro", TargetChatID: -100200, ActorID: 1}); err != nil {
			t.Fatal(err)
		}
	}
	fresh := queueTest(t, "ready", false)
	Dispatch(bot, nil)
	Dispatch(bot, nil)
	if loadDelivery(t, fresh.ID).State != "sent" || c.sends["-100200"] != 1 {
		t.Fatal("orphaned intros blocked a ready post")
	}
}
func TestRetryUsesLatestCampaignStatus(t *testing.T) {
	for _, kind := range []string{"registration_open", "compensation"} {
		t.Run(kind, func(t *testing.T) {
			bot, c := announcementFixture(t)
			root := queueTest(t, "campaign", false)
			if err := storage.DB.Model(&root).Update("kind", kind).Error; err != nil {
				t.Fatal(err)
			}
			c.failChannel = 400
			Dispatch(bot, nil)
			finalKind := "registration_closed"
			if kind == "compensation" {
				finalKind = "compensation_done"
			}
			if err := QueueEdit(storage.DB, "campaign:final", root.Key, finalKind, "finished", 1, false); err != nil {
				t.Fatal(err)
			}
			if err := Resolve(bot, root.ID, "频道公告重试", 0, 1); err != nil {
				t.Fatal(err)
			}
			Dispatch(bot, nil)
			if c.texts["-100200"] != "finished" || c.sends["-100200"] != 2 {
				t.Fatal("published obsolete status", c.texts["-100200"])
			}
		})
	}
}

func TestMissingPostIDRequiresConfirmationBeforeReminder(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "missing-id", true)
	if err := storage.DB.Model(&d).Update("state", "sent").Error; err != nil {
		t.Fatal(err)
	}
	if err := Recover(storage.DB); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if got := loadDelivery(t, d.ID); got.State != "uncertain" || c.sends["-100300"] != 0 || c.sends["-100200"] != 0 {
		t.Fatal("unusable post was treated as sent", got.State, c.sends)
	}
	if err := Resolve(bot, d.ID, "频道公告已发", 22, 1); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if c.sends["-100200"] != 0 || c.sends["-100300"] != 1 || !strings.Contains(c.texts["-100300"], "/22") {
		t.Fatal("incorrect manual recovery", c.sends)
	}
}
func TestMalformedIntroHasBoundedRetries(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "bad-key", false)
	if err := storage.DB.Model(&d).Update("kind", "lottery_intro").Error; err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if err := storage.DB.Model(&d).Update("retry_at", time.Time{}).Error; err != nil {
			t.Fatal(err)
		}
		Dispatch(bot, nil)
	}
	if got := loadDelivery(t, d.ID); got.State != "failed" || got.Attempts != 3 || c.sends["-100200"] != 0 {
		t.Fatal("invalid intro retried indefinitely", got.State, got.Attempts)
	}
}

func TestRecoveryRollsBackIfReminderRepairFails(t *testing.T) {
	bot, c := announcementFixture(t)
	post := queueTest(t, "interrupted", false)
	reminder := queueTest(t, "reminder", true)
	if err := storage.DB.Model(&post).Update("state", "sending").Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&reminder).Updates(map[string]any{"state": "sent", "message_id": 15, "reminder_state": "sending"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Exec(`CREATE TRIGGER reject_reminder_recovery BEFORE UPDATE OF reminder_state ON announcement_deliveries BEGIN SELECT RAISE(ABORT,'test rollback'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := Recover(storage.DB); err == nil {
		t.Fatal("expected failure")
	}
	if loadDelivery(t, post.ID).State != "sending" {
		t.Fatal("partial recovery committed")
	}
	if err := storage.DB.Exec("DROP TRIGGER reject_reminder_recovery").Error; err != nil {
		t.Fatal(err)
	}
	if err := Recover(storage.DB); err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if loadDelivery(t, post.ID).State != "uncertain" || loadDelivery(t, reminder.ID).ReminderState != "uncertain" || c.sends["-100200"] != 0 || c.sends["-100300"] != 0 {
		t.Fatal("unconfirmed send repeated")
	}
}

func TestIncompleteReminderReceipt(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing_chat", `{"ok":true,"result":{}}`},
		{"zero_id", `{"ok":true,"result":{"message_id":0,"chat":{"id":-100300}}}`},
		{"wrong_chat", `{"ok":true,"result":{"message_id":1,"chat":{"id":-100399}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, c := announcementFixture(t)
			d := queueTest(t, "missing-reminder", true)
			c.reminderResponse = tc.body
			Dispatch(bot, nil)
			Dispatch(bot, nil)
			r := loadDelivery(t, d.ID)
			if r.State != "sent" || r.ReminderState != "uncertain" || c.sends["-100300"] != 1 || c.sends["-100200"] != 1 {
				t.Fatal("incorrect receipt", r.ReminderState, c.sends)
			}
			var n int64
			if err := storage.DB.Model(&model.AutoDeleteMsg{}).Count(&n).Error; err != nil || n != 0 {
				t.Fatal("invalid receipt scheduled deletion", n, err)
			}
		})
	}
}

func TestLateEditCannotRevertNewerPost(t *testing.T) {
	bot, c := announcementFixture(t)
	root := queueTest(t, "post", true)
	Dispatch(bot, nil)
	for _, key := range []string{"old", "new"} {
		if err := QueueEdit(storage.DB, key, root.Key, "service_edit", key, 1, true); err != nil {
			t.Fatal(err)
		}
	}
	var old model.AnnouncementDelivery
	if err := storage.DB.Where("key = ?", "old").First(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&old).Updates(map[string]any{"state": "failed", "retry_at": time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if err := storage.DB.Model(&old).Update("retry_at", time.Time{}).Error; err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if c.edits != 1 || c.editText != "new" || c.sends["-100300"] != 2 {
		t.Fatal("old edit or reminder replayed", c.editText, c.edits, c.sends)
	}
}

func TestWrongChannelReceiptStopsReminder(t *testing.T) {
	bot, c := announcementFixture(t)
	d := queueTest(t, "wrong-channel", true)
	c.channelResponse = `{"ok":true,"result":{"message_id":3,"chat":{"id":-100399}}}`
	Dispatch(bot, nil)
	Dispatch(bot, nil)
	if got := loadDelivery(t, d.ID); got.State != "uncertain" || got.MessageID != 0 || c.sends["-100200"] != 1 || c.sends["-100300"] != 0 {
		t.Fatal("unverified channel post", got, c.sends)
	}
}

func TestLaterEditCancelsEarlierReminderRetry(t *testing.T) {
	bot, c := announcementFixture(t)
	root := queueTest(t, "original", true)
	Dispatch(bot, nil)
	if err := QueueEdit(storage.DB, "one", root.Key, "edit", "first", 1, true); err != nil {
		t.Fatal(err)
	}
	c.failGroup = 400
	Dispatch(bot, nil)
	var old model.AnnouncementDelivery
	if err := storage.DB.Where("key = ?", "one").First(&old).Error; err != nil || old.ReminderState != "failed" {
		t.Fatal(old.ReminderState, err)
	}
	if err := QueueEdit(storage.DB, "two", root.Key, "edit", "second", 1, true); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&old).Update("retry_at", time.Time{}).Error; err != nil {
		t.Fatal(err)
	}
	Dispatch(bot, nil)
	if loadDelivery(t, old.ID).ReminderState != "superseded" || c.sends["-100300"] != 3 || !strings.Contains(c.texts["-100300"], "second") {
		t.Fatal("older reminder replayed", c.sends)
	}
}

func TestReminderChecksForEditsAfterChatLookup(t *testing.T) {
	bot, c := announcementFixture(t)
	root := queueTest(t, "during-lookup", true)
	c.onGetChat = func() {
		if err := QueueEdit(storage.DB, "updated", root.Key, "service_edit", "updated", 1, true); err != nil {
			t.Error(err)
		}
	}
	Dispatch(bot, nil)
	Dispatch(bot, nil)
	if c.sends["-100300"] != 1 || !strings.Contains(c.texts["-100300"], "updated") {
		t.Fatal("stale reminder sent", c.sends)
	}
}
