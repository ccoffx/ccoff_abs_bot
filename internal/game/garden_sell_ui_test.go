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
	offers := gardenTodayHerbMarketOffers(time.Now())
	offer := offers[0]
	if offer.Limit == 1 {
		offer = offers[1]
	}
	gardenTestPlant(t, 1, offer.SeedKey)
	gardenTestMature(t)
	initialStock := offer.Limit + 8
	if err := GardenGrantInventoryInTx(db, 1, offer.HerbName, initialStock); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { telegram.ClearSession(1) })
	var mu sync.Mutex
	var panel, keyboard, target, lastSend string
	var rejectEdit, rejectPrompt bool
	promptID := 76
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
			if strings.HasPrefix(lastSend, gardenSellPrompt+"\n") {
				if rejectPrompt {
					fmt.Fprint(writer, `{"ok":false,"error_code":429,"description":"Too Many Requests"}`)
					return
				}
				promptID++
				fmt.Fprintf(writer, `{"ok":true,"result":{"message_id":%d,"chat":{"id":1,"type":"private"}}}`, promptID)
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
	click("garden:fields")
	click(button("一键收获"))
	checkPanel("收获 1 块田")
	button("留作炼丹")
	stock := readStock()
	click(button("去药铺回收"))
	checkPanel("当前积分：`100`", fmt.Sprintf("`%d` 株", stock))
	if button("种子商店") != "garden:shop" || strings.Contains(keyboard, "刷新药铺") {
		t.Fatal("expected seed shop in market navigation", keyboard)
	}
	click(button("回收 " + offer.HerbName))
	cfg, _ := GardenSeedByKey(offer.SeedKey)
	basePrice := GardenHerbBaseSellPrice(cfg)
	checkPanel(fmt.Sprintf("急收价：`%d`", offer.Price), fmt.Sprintf("回收 `%d` 株", offer.Limit))
	preset := button(fmt.Sprintf("按急收价回收 %d 株 · 约 %d 分", offer.Limit, offer.Limit*offer.Price))
	button(fmt.Sprintf("回收全部 · %d 株 · 约 %d 分", stock, offer.Limit*offer.Price+(stock-offer.Limit)*basePrice))
	button(fmt.Sprintf("回收 1 株 · 约 %d 分", offer.Price))
	cb.Message.MessageID = 55
	click(preset)
	cb.Message.MessageID = 42
	if readStock() != stock {
		t.Fatal("different panel sold inventory")
	}
	quotedPicker, _ := readGardenSellPicker(1)
	quotedPicker.UrgentPrice++
	saveGardenSellPicker(1, quotedPicker)
	click(preset)
	checkPanel("急收价格或额度已变化，本次未回收", fmt.Sprintf("急收价：`%d`", offer.Price))
	if readStock() != stock {
		t.Fatal("stale price sold inventory")
	}
	preset = button(fmt.Sprintf("按急收价回收 %d 株", offer.Limit))
	marketSale := model.GardenHerbMarketSale{
		UserID: 1, SeedKey: offer.SeedKey, DayKey: gardenHerbMarketDayKey(time.Now()), Quantity: 1,
	}
	if err := db.Create(&marketSale).Error; err != nil {
		t.Fatal(err)
	}
	click(preset)
	click(preset)
	checkPanel("急收价格或额度已变化，本次未回收", fmt.Sprintf("回收 `%d` 株", offer.Limit-1))
	if err := db.First(&marketSale, marketSale.ID).Error; err != nil || marketSale.Quantity != 1 || readStock() != stock {
		t.Fatal("stale quote consumed inventory or remaining quota", marketSale.Quantity, err)
	}
	if err := db.Model(&marketSale).UpdateColumn("quantity", 0).Error; err != nil {
		t.Fatal(err)
	}
	click("garden:sellqty:" + offer.SeedKey)
	preset = button(fmt.Sprintf("按急收价回收 %d 株", offer.Limit))
	click(preset)
	click(preset)
	remaining := stock - offer.Limit
	checkPanel("已回收", fmt.Sprintf("`%d` 株", remaining), fmt.Sprintf("当前积分：`%d`", 100+offer.Limit*offer.Price), fmt.Sprintf("剩余 `0/%d`", offer.Limit))
	if readStock() != remaining {
		t.Fatal("repeated preset sold excess stock")
	}
	click(button("回收 " + offer.HerbName))
	button(fmt.Sprintf("回收 1 株 · 约 %d 分", basePrice))
	if strings.Contains(keyboard, "按急收价回收") {
		t.Fatal("exhausted urgent quota still has a button", keyboard)
	}
	mu.Lock()
	rejectPrompt = true
	mu.Unlock()
	click(button("自定义数量"))
	mu.Lock()
	failure := lastSend
	rejectPrompt = false
	mu.Unlock()
	failedPicker, active := readGardenSellPicker(1)
	if !strings.Contains(failure, "本次未回收") || !strings.Contains(failure, "重新点击") || !active || failedPicker.PromptID != 0 || readStock() != remaining {
		t.Fatalf("failed prompt did not leave a retryable picker: %s %+v", failure, failedPicker)
	}
	click(button("自定义数量"))
	msg := &tgbotapi.Message{Chat: chat, From: user}
	if HandleGardenSellReply(bot, msg, "2") {
		t.Fatal("ordinary message was consumed")
	}
	if !strings.Contains(lastSend, fmt.Sprintf("当前持有 %d 株，可输入 1–%d 的整数", remaining, remaining)) {
		t.Fatal("prompt did not show current range", lastSend)
	}
	msg.ReplyToMessage = &tgbotapi.Message{MessageID: promptID, Text: lastSend, From: &bot.Self}
	if HandleGardenSellReply(bot, msg, "药园") {
		t.Fatal("recognized command swallowed by reply handler")
	}
	if !HandleGardenSellReply(bot, msg, "0") || readStock() != remaining {
		t.Fatal("invalid quantity changed inventory")
	}
	if err := db.Model(&model.Inventory{}).Where("user_id = ? AND item_name = ?", 1, offer.HerbName).
		UpdateColumn("quantity", remaining-1).Error; err != nil {
		t.Fatal(err)
	}
	if !HandleGardenSellReply(bot, msg, fmt.Sprint(remaining)) || readStock() != remaining-1 {
		t.Fatal("reply with stale stock changed inventory")
	}
	remaining--
	if !strings.Contains(lastSend, "输入的数量超过可回收库存") ||
		!strings.Contains(lastSend, fmt.Sprintf("当前持有 %d 株，可输入 1–%d 的整数", remaining, remaining)) {
		t.Fatal("retry prompt did not show updated range", lastSend)
	}
	retryPrompt := &tgbotapi.Message{MessageID: promptID, Text: lastSend, From: &bot.Self}
	if !HandleGardenSellReply(bot, msg, "1") || readStock() != remaining {
		t.Fatal("superseded prompt sold inventory")
	}
	msg.ReplyToMessage = retryPrompt
	custom := fmt.Sprint(remaining - 1)
	if !HandleGardenSellReply(bot, msg, custom) || !HandleGardenSellReply(bot, msg, custom) || readStock() != 1 {
		t.Fatal("custom quantity did not settle exactly once")
	}
	checkPanel("×"+custom, "`1` 株")
	click(button("回收 " + offer.HerbName))
	all := button("回收 1 株（全部）")
	picker, active := readGardenSellPicker(1)
	if !active {
		t.Fatal("picker not active")
	}
	picker.ExpiresAt = time.Now().Add(-time.Second)
	saveGardenSellPicker(1, picker)
	click(all)
	if readStock() != 1 {
		t.Fatal("expired picker sold inventory")
	}
	click("garden:sellqty:" + offer.SeedKey)
	all = button("回收 1 株（全部）")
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
