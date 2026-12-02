package game

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestGardenHarvestAndSaleRefreshSamePanel(t *testing.T) {
	db := setupGardenProgressDB(t)
	gardenTestZeroEntropy(t)
	offer := gardenTodayHerbMarketOffers(time.Now())[0]
	gardenTestPlant(t, 1, offer.SeedKey)
	gardenTestMature(t)
	if err := GardenGrantInventoryInTx(db, 1, offer.HerbName, 8); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { telegram.ClearSession(1) })
	var mu sync.Mutex
	var panel, keyboard, target, lastSend string
	var rejectEdit, rejectPrompt bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(request.URL.Path, "/getMe"):
			fmt.Fprint(writer, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
		case strings.HasSuffix(request.URL.Path, "/answerCallbackQuery"):
			fmt.Fprint(writer, `{"ok":true,"result":true}`)
		case strings.HasSuffix(request.URL.Path, "/editMessageText"):
			if rejectEdit {
				fmt.Fprint(writer, `{"ok":false,"error_code":400,"description":"message to edit not found"}`)
				return
			}
			panel, keyboard, target = request.FormValue("text"), request.FormValue("reply_markup"), request.FormValue("message_id")
			fmt.Fprint(writer, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
		default:
			lastSend = request.FormValue("text")
			if rejectPrompt && lastSend == gardenSellPrompt {
				fmt.Fprint(writer, `{"ok":false,"error_code":429,"description":"Too Many Requests"}`)
				return
			}
			fmt.Fprint(writer, `{"ok":true,"result":{"message_id":77,"chat":{"id":1,"type":"private"}}}`)
		}
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	chat, user := &tgbotapi.Chat{ID: 1, Type: "private"}, &tgbotapi.User{ID: 1}
	cb := &tgbotapi.CallbackQuery{ID: "garden-sale", From: user, Message: &tgbotapi.Message{MessageID: 42, Chat: chat}}
	click := func(data string) {
		t.Helper()
		cb.Data = data
		if !HandleGardenCallback(bot, cb) {
			t.Fatalf("unhandled %s", data)
		}
	}
	button := func(label string) string {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		var markup tgbotapi.InlineKeyboardMarkup
		if err := json.Unmarshal([]byte(keyboard), &markup); err != nil {
			t.Fatal(err)
		}
		for _, row := range markup.InlineKeyboard {
			for _, key := range row {
				if strings.Contains(key.Text, label) && key.CallbackData != nil && len(*key.CallbackData) <= 64 {
					return *key.CallbackData
				}
			}
		}
		t.Fatalf("missing %s: %s", label, keyboard)
		return ""
	}
	checkPanel := func(want ...string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		for _, fragment := range want {
			if target != "42" || !strings.Contains(panel, fragment) {
				t.Fatalf("expected original panel to contain %q, got message %s: %s", fragment, target, panel)
			}
		}
	}
	readStock := func() int {
		t.Helper()
		inventory, err := gardenInventoryByNamesWithError(1, []string{offer.HerbName})
		if err != nil {
			t.Fatal(err)
		}
		return inventory[offer.HerbName]
	}
	click("garden:harvestall")
	checkPanel("收获 1 块田")
	button("留作炼丹")
	stock := readStock()
	click(button("去药铺回收"))
	checkPanel("当前积分：`100`", fmt.Sprintf("`%d` 株", stock))
	click(button("回收 " + offer.HerbName))
	cfg, _ := GardenSeedByKey(offer.SeedKey)
	rolled := min(3, offer.Limit)
	points := rolled*offer.Price + (3-rolled)*GardenHerbBaseSellPrice(cfg)
	checkPanel(fmt.Sprintf("急收价：`%d`", offer.Price), fmt.Sprintf("回收 `%d` 株", offer.Limit))
	preset := button(fmt.Sprintf("3 株 · 约 %d 分", points))
	cb.Message.MessageID = 55
	click(preset)
	cb.Message.MessageID = 42
	if readStock() != stock {
		t.Fatal("different panel sold inventory")
	}
	click(preset)
	click(preset)
	checkPanel("已回收", fmt.Sprintf("`%d` 株", stock-3), fmt.Sprintf("当前积分：`%d`", 100+points), fmt.Sprintf("剩余 `%d/%d`", offer.Limit-rolled, offer.Limit))
	if readStock() != stock-3 {
		t.Fatal("repeated preset sold excess stock")
	}
	click(button("回收 " + offer.HerbName))
	mu.Lock()
	rejectPrompt = true
	mu.Unlock()
	click(button("自定义数量"))
	mu.Lock()
	failure := lastSend
	rejectPrompt = false
	mu.Unlock()
	failedPicker, active := readGardenSellPicker(1)
	if !strings.Contains(failure, "本次未回收") || !strings.Contains(failure, "重新点击") || !active || failedPicker.PromptID != 0 || readStock() != stock-3 {
		t.Fatalf("failed prompt did not leave a retryable picker: %s %+v", failure, failedPicker)
	}
	click(button("自定义数量"))
	msg := &tgbotapi.Message{Chat: chat, From: user}
	if HandleGardenSellReply(bot, msg, "2") {
		t.Fatal("ordinary message was consumed")
	}
	msg.ReplyToMessage = &tgbotapi.Message{MessageID: 77, Text: gardenSellPrompt, From: &bot.Self}
	if HandleGardenSellReply(bot, msg, "药园") {
		t.Fatal("recognized command swallowed by reply handler")
	}
	if !HandleGardenSellReply(bot, msg, "0") || readStock() != stock-3 {
		t.Fatal("invalid quantity changed inventory")
	}
	if !HandleGardenSellReply(bot, msg, "2") || !HandleGardenSellReply(bot, msg, "2") || readStock() != stock-5 {
		t.Fatal("custom quantity did not settle exactly once")
	}
	checkPanel("×2", fmt.Sprintf("`%d` 株", stock-5))
	click(button("回收 " + offer.HerbName))
	all := button("回收全部")
	picker, active := readGardenSellPicker(1)
	if !active {
		t.Fatal("picker not active")
	}
	picker.ExpiresAt = time.Now().Add(-time.Second)
	saveGardenSellPicker(1, picker)
	click(all)
	if readStock() != stock-5 {
		t.Fatal("expired picker sold inventory")
	}
	click("garden:sellqty:" + offer.SeedKey)
	all = button("回收全部")
	mu.Lock()
	rejectEdit = true
	mu.Unlock()
	click(all)
	click(all)
	mu.Lock()
	if !strings.Contains(lastSend, "已回收") || !strings.Contains(lastSend, "暂未收获可回收药草") {
		t.Error("uneditable panel did not fall back to a fresh receipt", lastSend)
	}
	mu.Unlock()
	var sales int64
	if err := db.Model(&model.PointTransaction{}).Where("type = ?", "garden_herb_sell").Count(&sales).Error; err != nil || sales != 3 || readStock() != 0 {
		t.Fatalf("want three sales and no stock: sales=%d err=%v", sales, err)
	}
}
