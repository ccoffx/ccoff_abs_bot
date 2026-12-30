package market

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestSpiritFireSeekingAndCollectionCards(t *testing.T) {
	now := setupFireMarket(t)
	t.Cleanup(func() { telegram.ClearSession(1) })
	if err := storage.DB.AutoMigrate(&model.DailyListeningStat{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.SpiritFire{}).Where("id = ?", 18).Updates(map[string]any{"owner_id": 1, "name": "<&青炎>", "acquired_at": now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.SpiritFireWallet{UserID: 1, Scrolls: 2}).Error; err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var text, keyboard, method, parseMode string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, "/getMe"):
			fmt.Fprint(writer, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
		case strings.HasSuffix(request.URL.Path, "/answerCallbackQuery"):
			fmt.Fprint(writer, `{"ok":true,"result":true}`)
		default:
			mu.Lock()
			text, keyboard, method, parseMode = request.FormValue("text"), request.FormValue("reply_markup"), request.URL.Path, request.FormValue("parse_mode")
			mu.Unlock()
			fmt.Fprint(writer, `{"ok":true,"result":{"message_id":17,"chat":{"id":1,"type":"private"}}}`)
		}
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	msg := &tgbotapi.Message{MessageID: 17, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, From: &tgbotapi.User{ID: 1}}
	click := func(data string) {
		t.Helper()
		if !game.HandleSpiritFireCallback(bot, &tgbotapi.CallbackQuery{ID: "cb", Data: data, From: msg.From, Message: msg}) {
			t.Fatalf("unhandled callback %s", data)
		}
	}
	button := func(label string) string {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		var keys tgbotapi.InlineKeyboardMarkup
		if err := json.Unmarshal([]byte(keyboard), &keys); err != nil {
			t.Fatal(err, keyboard)
		}
		for _, row := range keys.InlineKeyboard {
			for _, key := range row {
				if strings.Contains(key.Text, label) && key.CallbackData != nil && len(*key.CallbackData) <= 64 {
					return *key.CallbackData
				}
			}
		}
		t.Fatalf("missing button %q: %s", label, keyboard)
		return ""
	}
	card := func(want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !strings.Contains(text, want) || parseMode != "HTML" || len([]rune(text)) >= 4096 {
			t.Fatalf("expected valid HTML card containing %q, got %s", want, text)
		}
	}
	click("sf:seek")
	staleBatch := button("10 次 · 1000")
	click(button("1 次 · 100"))
	card("最多 100 积分")
	confirm := button("确认")
	click(confirm)
	card("今日剩余：9 / 10 次")
	mu.Lock()
	edited := strings.HasSuffix(method, "/editMessageText")
	mu.Unlock()
	if !edited {
		t.Fatal("did not edit the existing message")
	}
	click(confirm)
	card("积分：9900")
	click(staleBatch)
	card("还可抽 9 次")
	click(button("9 次 · 900"))
	card("最多 900 积分")
	confirm = button("确认")
	click(button("取消"))
	click(confirm)
	card("已取消或不可用")
	click(button("我的异火"))
	click(button("我的收藏"))
	click(button("青炎"))
	card("&lt;&amp;青炎&gt;")
	card("首次免费")
	click("sf:equip:18")
	card("请先掌控")
	click(button("掌控此火"))
	card("仅免费一次")
	click(button("确认"))
	card("已掌控此异火")
	click(button("仅启用此火"))
	card("次日生效")
	click(button("调整搭配"))
	card("已选 1 种")
	var other model.SpiritFire
	if err := storage.DB.First(&other, 19).Error; err != nil {
		t.Fatal(err)
	}
	if button(other.Name) != "sf:own:19" {
		t.Fatal("unmastered flame selectable")
	}
	card("1,500 积分 + 1 本古卷")
	click(button("清空选择"))
	click(button("保存搭配"))
	ids, err := spiritfire.LoadoutAt(storage.DB, 1, spiritfire.Tomorrow(time.Now()))
	if err != nil || len(ids) != 0 {
		t.Fatalf("clear failed: %v %v", ids, err)
	}
	click("sf:own:19")
	click(button("掌控此火"))
	card("1,500 积分 + 1 本古卷")
	click(button("确认"))
	card("已掌控此异火")
	click(button("调整搭配"))
	click(button("青炎"))
	click(button(other.Name))
	card("草稿 +16%")
	click(button("保存搭配"))
	ids, err = spiritfire.LoadoutAt(storage.DB, 1, spiritfire.Tomorrow(time.Now()))
	if err != nil || !slices.Equal(ids, []uint{18, 19}) {
		t.Fatalf("fusion failed: %v %v", ids, err)
	}
	click("sf:own:18")
	click(button("回收"))
	click(button("确认"))
	card("异火已回收")
	click("sf:own:19")
	click(button("放弃"))
	click(button("确认"))
	card("已放弃异火")
	card("已掌控 0 种")
	card("500 积分 · 免古卷")
	click(button("异火图鉴"))
	click(button("下一页"))
	card("第 2 / 4 页")
}

func TestFireCardListingReplyAndReplay(t *testing.T) {
	now := setupFireMarket(t)
	bot, msg, last := newMarketplacePricingBot(t)
	t.Cleanup(func() { telegram.ClearSession(1) })
	cb := &tgbotapi.CallbackQuery{ID: "cb", From: msg.From, Message: &tgbotapi.Message{MessageID: 1, Chat: msg.Chat}}
	click := func(data string) {
		t.Helper()
		cb.Data = data
		if !HandleSpiritFireListingCallback(bot, cb) && !game.HandleSpiritFireCallback(bot, cb) {
			t.Fatalf("unhandled %s", data)
		}
	}
	click("sf:own:19")
	if !strings.Contains(last(), "未上架") {
		t.Fatal(last())
	}
	click("fl:start:19")
	session, draft, active := getFireListingDraft(1)
	if !active || draft.PromptID == 0 || last() != firePricePrompt {
		t.Fatalf("missing price prompt: %+v %s", draft, last())
	}
	if HandleSpiritFirePriceReply(bot, msg, "2000") {
		t.Fatal("ordinary message was consumed")
	}
	msg.ReplyToMessage = &tgbotapi.Message{MessageID: draft.PromptID, From: &bot.Self, Text: "普通消息"}
	if HandleSpiritFirePriceReply(bot, msg, "2000") {
		t.Fatal("unrelated reply was consumed")
	}
	msg.ReplyToMessage.Text = firePricePrompt
	if HandleSpiritFirePriceReply(bot, msg, "异火寻缘") {
		t.Fatal("regular bot command was consumed as a price")
	}
	draft.ExpiresAt = now.Add(-time.Minute)
	saveFireListingDraft(session, draft)
	if !HandleSpiritFirePriceReply(bot, msg, "2000") || !strings.Contains(last(), "已失效") {
		t.Fatal("expired reply did not get a recovery hint")
	}
	draft.ExpiresAt = now.Add(10 * time.Minute)
	saveFireListingDraft(session, draft)
	if !HandleSpiritFirePriceReply(bot, msg, "2400") || !strings.Contains(last(), "1700–2300") {
		t.Fatalf("invalid price was not explained: %s", last())
	}
	if !HandleSpiritFirePriceReply(bot, msg, "2000") || !strings.Contains(last(), "确认上架") {
		t.Fatalf("corrected price did not create a confirmation card: %s", last())
	}
	_, draft, _ = getFireListingDraft(1)
	if draft.QuoteID == "" {
		t.Fatal("missing quote")
	}
	var fire model.SpiritFire
	checkFire := func() {
		t.Helper()
		if err := storage.DB.First(&fire, 19).Error; err != nil {
			t.Fatal(err)
		}
	}
	checkFire()
	if fire.ListingID != 0 {
		t.Fatal("pricing locked the fire before confirmation")
	}
	click("fl:confirm:" + draft.QuoteID)
	checkFire()
	if fire.ListingID == 0 || !strings.Contains(last(), "挂牌回执") {
		t.Fatalf("listing did not complete: %+v %s", fire, last())
	}
	listingID := fire.ListingID
	click("fl:confirm:" + draft.QuoteID)
	var count int64
	if err := storage.DB.Model(&model.MarketplaceListing{}).Where("listing_type = ?", spiritfire.ListingType).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("duplicate listing: %d %v", count, err)
	}
	click(fmt.Sprintf("fl:delist:19:%d", listingID))
	checkFire()
	if fire.ListingID != 0 || !strings.Contains(last(), "已下架") {
		t.Fatalf("listing was not unlocked: %+v %s", fire, last())
	}
	click("fl:confirm:" + draft.QuoteID)
	checkFire()
	if fire.ListingID != 0 {
		t.Fatal("replay recreated delisted listing")
	}
}

func TestFireListingConfirmationDeliveryFailureCanRetryOriginalPrompt(t *testing.T) {
	now := setupFireMarket(t)
	t.Cleanup(func() { telegram.ClearSession(1) })
	var mu sync.Mutex
	var lastSend string
	var confirmationEdits int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		text := request.FormValue("text")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(request.URL.Path, "/getMe"):
			fmt.Fprint(writer, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
			return
		case strings.HasSuffix(request.URL.Path, "/editMessageText") && strings.Contains(text, "确认上架"):
			confirmationEdits++
			if confirmationEdits == 1 {
				fmt.Fprint(writer, `{"ok":false,"error_code":429,"description":"Too Many Requests"}`)
				return
			}
		case strings.HasSuffix(request.URL.Path, "/sendMessage"):
			lastSend = text
		}
		fmt.Fprint(writer, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}, ReplyToMessage: &tgbotapi.Message{MessageID: 77, From: &bot.Self, Text: firePricePrompt}}
	saveFireListingDraft(telegram.GetSession(1), fireListingDraft{FireID: 19, AcquiredAt: now, MessageID: 42, PromptID: 77, ExpiresAt: now.Add(15 * time.Minute)})
	if !HandleSpiritFirePriceReply(bot, msg, "2000") {
		t.Fatal("price reply was not handled")
	}
	mu.Lock()
	failure := lastSend
	mu.Unlock()
	_, draft, active := getFireListingDraft(1)
	if !strings.Contains(failure, "未上架") || !strings.Contains(failure, "回复原定价提示重试") || !active || draft.QuoteID != "" {
		t.Fatalf("failed confirmation did not leave retry guidance and original prompt: %s %+v", failure, draft)
	}
	var quotes int64
	if err := storage.DB.Model(&model.SpiritFireQuote{}).Where("action = ?", fireListingAction).Count(&quotes).Error; err != nil || quotes != 0 {
		t.Fatalf("failed confirmation left %d quotes: %v", quotes, err)
	}
	if !HandleSpiritFirePriceReply(bot, msg, "2000") {
		t.Fatal("original prompt was not retryable")
	}
	_, draft, active = getFireListingDraft(1)
	if !active || draft.QuoteID == "" || draft.MessageID != 42 {
		t.Fatalf("retry did not create a confirmation on the original card: %+v", draft)
	}
}

func TestFireListingQuoteRejectsStaleTermsAndOwnership(t *testing.T) {
	for _, change := range []string{"owner", "epoch", "pricing", "expiry"} {
		t.Run(change, func(t *testing.T) {
			now := setupFireMarket(t)
			var fire model.SpiritFire
			if err := storage.DB.First(&fire, 19).Error; err != nil {
				t.Fatal(err)
			}
			draft := fireListingDraft{FireID: fire.ID, AcquiredAt: fire.AcquiredAt, ExpiresAt: now.Add(15 * time.Minute)}
			quote, _, err := fireListingQuote(storage.DB, 1, draft, 2000, now)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "owner":
				err = storage.DB.Model(&fire).Update("owner_id", 2).Error
			case "epoch":
				err = storage.DB.Model(&fire).Update("acquired_at", now.Add(time.Second)).Error
			case "pricing":
				rules := spiritfire.DefaultRules()
				rules.Prices[fire.Grade] += 100
				err = storage.DB.Model(&model.SpiritFireRules{}).Where("effective_day = ?", spiritfire.Day(now)).Update("json", spiritfire.Encode(rules)).Error
			case "expiry":
				now = draft.ExpiresAt
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, created, err := confirmFireListing(storage.DB, 1, "seller", quote.ID, now); err == nil || created || (change == "pricing" && !errors.Is(err, spiritfire.ErrChanged)) {
				t.Fatalf("stale confirmation permitted: created=%t err=%v", created, err)
			}
		})
	}
}
