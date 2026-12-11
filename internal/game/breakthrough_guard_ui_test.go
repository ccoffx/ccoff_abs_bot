package game

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
)

func TestReplacedBreakthroughQuoteRequiresReplyToLatestPrice(t *testing.T) {
	setupGuardTestDB(t)
	oldConfig := config.AppConfig
	config.AppConfig = &config.Config{}
	t.Cleanup(func() {
		config.AppConfig = oldConfig
		telegram.ClearSession(1)
	})
	var messageID atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"TestBot"}}`)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"chat":{"id":1,"type":"private"}}}`, messageID.Add(1))
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	rules := GetCultivationRules()
	req := rules.Breakthroughs[2]
	if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{
		"major_realm": 2, "minor_realm": 9, "tribulation_fails": req.GuaranteeFailCount,
	}).Error; err != nil {
		t.Fatal(err)
	}
	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}}
	HandleBreakthroughRequest(bot, msg)
	oldPrompt := int(messageID.Load())
	req.PointsCost += 50
	rules.Breakthroughs[2] = req
	cultivationRuleCache.mu.Lock()
	cultivationRuleCache.rules = rules
	cultivationRuleCache.mu.Unlock()
	HandleBreakthroughRequest(bot, msg)
	newPrompt := int(messageID.Load())
	const confirm = "确认代购并渡劫"
	for _, reply := range []*tgbotapi.Message{nil, {MessageID: oldPrompt}} {
		msg.ReplyToMessage = reply
		HandleBreakthroughConfirmation(bot, msg, nil, confirm)
		if balance := guardTestBalance(t, 1); balance != 5000 {
			t.Fatalf("confirmation for replaced quote changed balance to %d", balance)
		}
	}
	msg.ReplyToMessage = &tgbotapi.Message{MessageID: newPrompt}
	HandleBreakthroughConfirmation(bot, msg, nil, confirm)
	var attempt model.BreakthroughAttempt
	if err := storage.DB.Where("user_id = ?", 1).First(&attempt).Error; err != nil || attempt.ResourceCostPoints != req.PointsCost {
		t.Fatalf("latest quote did not settle at %d points: %+v, %v", req.PointsCost, attempt, err)
	}
}

func TestOldGroupConfirmationCannotUseNextRealmMaterial(t *testing.T) {
	setupGuardTestDB(t)
	previousConfig := config.AppConfig
	config.AppConfig = &config.Config{}
	const groupID = -100
	t.Cleanup(func() {
		config.AppConfig = previousConfig
		telegram.ClearSession(1)
		telegram.ClearGroupSession(1, groupID)
	})
	rules := GetCultivationRules()
	first := rules.Breakthroughs[1]
	first.CooldownHours = 1
	rules.Breakthroughs[1] = first
	cultivationRuleCache.mu.Lock()
	cultivationRuleCache.rules = rules
	cultivationRuleCache.mu.Unlock()
	if err := storage.DB.AutoMigrate(&model.AutoDeleteMsg{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.Cultivation{}).Where("user_id = ?", 1).Updates(map[string]any{
		"major_realm": 1, "minor_realm": 9, "tribulation_fails": first.GuaranteeFailCount,
	}).Error; err != nil {
		t.Fatal(err)
	}
	secondPill := rules.Breakthroughs[2].PillName
	for _, pill := range []string{first.PillName, secondPill} {
		if err := storage.DB.Create(&model.Inventory{UserID: 1, ItemName: pill, Quantity: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"TestBot","username":"test_bot"}}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":123,"chat":{"id":1,"type":"private"}}}`)
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	user := &tgbotapi.User{ID: 1}
	group := &tgbotapi.Message{MessageID: 1, Chat: &tgbotapi.Chat{ID: groupID, Type: "supergroup"}, From: user}
	private := &tgbotapi.Message{MessageID: 2, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, From: user}
	HandleBreakthroughRequest(bot, group)
	HandleBreakthroughRequest(bot, private)
	if session := telegram.FindGroupSession(1, groupID); session == nil || session.GetStep() != "WAITING_CONFIRM_BREAKTHROUGH" {
		t.Fatal("group preflight did not create a confirmation")
	}
	group.ReplyToMessage = &tgbotapi.Message{MessageID: 123}
	private.ReplyToMessage = &tgbotapi.Message{MessageID: 123}
	HandleBreakthroughConfirmation(bot, private, nil, "确认渡劫")
	var cul model.Cultivation
	if err := storage.DB.Where("user_id = ?", 1).First(&cul).Error; err != nil || cul.MajorRealm != 2 {
		t.Fatalf("first breakthrough failed: realm=%d err=%v", cul.MajorRealm, err)
	}
	// The next peak is reached after cooldown while the old group draft is alive.
	if err := storage.DB.Model(&cul).Updates(map[string]any{
		"minor_realm": 9, "consolidate_until": time.Now().Add(-time.Second),
	}).Error; err != nil {
		t.Fatal(err)
	}
	HandleBreakthroughConfirmation(bot, group, nil, "确认渡劫")
	var attempts int64
	if err := storage.DB.Model(&model.BreakthroughAttempt{}).Where("user_id = ?", 1).Count(&attempts).Error; err != nil || attempts != 1 {
		t.Fatalf("old prompt caused another breakthrough: attempts=%d err=%v", attempts, err)
	}
	var pill model.Inventory
	if err := storage.DB.Where("user_id = ? AND item_name = ?", 1, secondPill).First(&pill).Error; err != nil || pill.Quantity != 1 {
		t.Fatalf("old prompt affected next realm material: quantity=%d err=%v", pill.Quantity, err)
	}
}

func TestBreakthroughGuardTelegramRecruitmentAndSettlement(t *testing.T) {
	for _, failPublication := range []bool{false, true} {
		t.Run(fmt.Sprint(failPublication), func(t *testing.T) {
			setupGuardTestDB(t)
			previousConfig := config.AppConfig
			config.AppConfig = &config.Config{NoticeGroupID: -100}
			t.Cleanup(func() { config.AppConfig = previousConfig })
			if err := storage.DB.AutoMigrate(&model.AutoDeleteMsg{}); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			lastEdit := ""
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/getMe"):
					fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"TestBot","username":"test_bot"}}`)
				case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
					fmt.Fprint(w, `{"ok":true,"result":true}`)
				default:
					if failPublication && strings.HasSuffix(r.URL.Path, "/sendMessage") && r.Form.Get("reply_markup") != "" {
						fmt.Fprint(w, `{"ok":false,"error_code":403,"description":"forbidden"}`)
						return
					}
					if strings.HasSuffix(r.URL.Path, "/editMessageText") {
						var markup struct {
							InlineKeyboard [][]tgbotapi.InlineKeyboardButton `json:"inline_keyboard"`
						}
						if err := json.Unmarshal([]byte(r.Form.Get("reply_markup")), &markup); err != nil || markup.InlineKeyboard == nil {
							t.Errorf("Telegram rejects a null keyboard: %s", r.Form.Get("reply_markup"))
							fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"field inline_keyboard must be of type Array"}`)
							return
						}
						mu.Lock()
						lastEdit = r.Form.Get("text")
						mu.Unlock()
					}
					_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"message_id": 123, "chat": map[string]interface{}{"id": json.Number(r.Form.Get("chat_id")), "type": "supergroup"}, "text": r.Form.Get("text")}})
				}
			}))
			t.Cleanup(server.Close)
			bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			source := &tgbotapi.Message{MessageID: 7, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, From: &tgbotapi.User{ID: 1, FirstName: "道友"}}
			BeginBreakthroughWithGuards(bot, source, "USE_INVENTORY")
			var ritual model.BreakthroughRitual
			if err := storage.DB.Order("id DESC").First(&ritual).Error; err != nil {
				t.Fatal(err)
			}
			if failPublication {
				if ritual.Status != BreakthroughRitualCancelled || guardTestBalance(t, 1) != 5000 {
					t.Fatal("failed publication left an active request or consumed resources")
				}
				return
			}
			if ritual.Status != BreakthroughRitualWaiting || ritual.ChatID != -100 || ritual.MessageID != 123 {
				t.Fatalf("recruitment not activated: %+v", ritual)
			}
			var cleanupCount int64
			if err := storage.DB.Model(&model.AutoDeleteMsg{}).Where("chat_id = ? AND message_id = ?", ritual.ChatID, ritual.MessageID).Count(&cleanupCount).Error; err != nil || cleanupCount != 1 {
				t.Fatalf("recruitment panel missing automatic cleanup: count=%d err=%v", cleanupCount, err)
			}
			cb := &tgbotapi.CallbackQuery{ID: "guard", From: &tgbotapi.User{ID: 2, FirstName: "护道者"}, Message: &tgbotapi.Message{MessageID: 123, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}}, Data: fmt.Sprintf("btguard:%d:join", ritual.ID)}
			if !HandleBreakthroughGuardCallback(bot, cb) || guardTestBalance(t, 2) != 95 {
				t.Fatal("callback did not charge exactly five points")
			}
			HandleBreakthroughGuardCallback(bot, cb)
			if guardTestBalance(t, 2) != 95 {
				t.Fatal("duplicate callback charged twice")
			}
			for id := int64(3); id <= 6; id++ {
				cb.From = &tgbotapi.User{ID: id, FirstName: fmt.Sprintf("护道者%d", id)}
				HandleBreakthroughGuardCallback(bot, cb)
				if guardTestBalance(t, id) != 95 {
					t.Fatalf("guard %d was not charged exactly once", id)
				}
			}
			cb.From = source.From
			cb.Data = fmt.Sprintf("btguard:%d:start", ritual.ID)
			HandleBreakthroughGuardCallback(bot, cb)
			ProcessDueBreakthroughRituals(bot, time.Now())
			var settled model.BreakthroughRitual
			if err := storage.DB.First(&settled, ritual.ID).Error; err != nil || settled.Status != BreakthroughRitualSettled {
				t.Fatalf("scheduler did not settle: %+v %v", settled, err)
			}
			var attempt model.BreakthroughAttempt
			if err := storage.DB.First(&attempt, settled.AttemptID).Error; err != nil {
				t.Fatal(err)
			}
			want := 95
			if attempt.Result == "success" {
				want = 105
			}
			for id := int64(2); id <= 6; id++ {
				if guardTestBalance(t, id) != want {
					t.Fatalf("incorrect payout for guard %d", id)
				}
			}
			if guardTestBalance(t, 7) != 100 || attempt.GuardCount != 5 {
				t.Fatal("bystander charged or fifth guard missing from settlement")
			}
			ProcessDueBreakthroughRituals(bot, time.Now())
			if guardTestBalance(t, 2) != want {
				t.Fatal("scheduler retry paid twice")
			}
			waitBreakthroughPanels(t)
			mu.Lock()
			text := lastEdit
			mu.Unlock()
			if !strings.Contains(text, "已结算") || !strings.Contains(text, "护道人数：5") {
				t.Fatalf("final group panel not updated: %s", text)
			}
			for index, name := range []string{"护道者", "护道者3", "护道者4", "护道者5", "护道者6"} {
				if !strings.Contains(text, fmt.Sprintf(`🤝 <a href="tg://user?id=%d">%s</a>`, index+2, name)) {
					t.Errorf("settled panel lost participant %s: %s", name, text)
				}
			}
			refreshBreakthroughRitualPanel(bot, ritual.ID, nil)
			waitBreakthroughPanels(t)
			mu.Lock()
			retriedText := lastEdit
			mu.Unlock()
			if retriedText != text {
				t.Fatalf("panel rebuilt from storage changed participants: %s", retriedText)
			}
		})
	}
}
