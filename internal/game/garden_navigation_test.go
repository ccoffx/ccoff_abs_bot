package game

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestGardenOpeningRequiresExactConfirmedQuote(t *testing.T) {
	db := setupGardenProgressDB(t)
	gardenBatchPlots(t, 1)
	t.Cleanup(func() { telegram.ClearSession(1) })
	edits := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, "/getMe"):
			fmt.Fprint(writer, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
		case strings.HasSuffix(request.URL.Path, "/editMessageText"):
			edits <- request.FormValue("text") + "\n" + request.FormValue("reply_markup")
			fmt.Fprint(writer, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
		default:
			fmt.Fprint(writer, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(server.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	click := func(data string) string {
		t.Helper()
		cb := &tgbotapi.CallbackQuery{ID: "garden-open", From: &tgbotapi.User{ID: 1}, Data: data,
			Message: &tgbotapi.Message{MessageID: 42, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}}}
		if !HandleGardenCallback(bot, cb) || len(edits) != 1 {
			t.Fatal("callback did not update panel", data)
		}
		return <-edits
	}
	assertState := func(wantPoints int, wantPlots, wantCharges int64) {
		t.Helper()
		var wallet model.User
		var plots, charges int64
		for _, err := range []error{
			db.Where("telegram_id = ?", 1).Take(&wallet).Error,
			db.Model(&model.GardenPlot{}).Where("user_id = ?", 1).Count(&plots).Error,
			db.Model(&model.PointTransaction{}).Count(&charges).Error,
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		if wallet.Points != wantPoints || plots != wantPlots || charges != wantCharges {
			t.Fatalf("points=%d plots=%d charges=%d", wallet.Points, plots, charges)
		}
	}
	if panel := click("garden:open"); !strings.Contains(panel, "garden:open:2:20") {
		t.Fatal(panel)
	}
	quote := func() string {
		t.Helper()
		panel := click("garden:open:2:20")
		prefix := "garden:openconfirm:2:20:"
		_, tail, found := strings.Cut(panel, prefix)
		if !found || !strings.Contains(panel, "取消") {
			t.Fatal(panel)
		}
		suffix, _, _ := strings.Cut(tail, `"`)
		return prefix + suffix
	}
	old := quote()
	click("garden:fields")
	click(old)
	click(strings.Replace(old, ":2:20:", ":2:19:", 1))
	assertState(100, 1, 0)
	current := quote()
	if old == current {
		t.Fatal("reopened quote reused cancelled callback")
	}
	if panel := click(current); !strings.Contains(panel, "已开垦第 2 块灵田") {
		t.Fatal(panel)
	}
	click(current)
	click("garden:open:2:20")
	if err := gardenOpenNextPlot(1, 2, 20); !errors.Is(err, errGardenPlotQuoteStale) {
		t.Fatal("transaction accepted stale quote", err)
	}
	assertState(80, 2, 1)
}

func TestGardenOneClickHarvestAboveOneClickPlanting(t *testing.T) {
	db := setupGardenProgressDB(t)
	gardenBatchPlots(t, 3)
	first := gardenTestPlant(t, 1, "qingling")
	gardenTestPlant(t, 2, "qingling")
	_, fields := renderGardenFields(1)
	if gardenHasCallback(fields, "garden:harvestall") {
		t.Fatal("harvest displayed before any plot matured")
	}
	if err := db.Model(&first).Update("matures_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	_, home := renderGardenHome(1)
	if gardenHasCallback(home, "garden:harvestall") {
		t.Fatal("harvest displayed on the garden home", home)
	}
	checkHarvest := func(rowIndex int, wantLabel string) {
		t.Helper()
		_, fields := renderGardenFields(1)
		rows := fields.InlineKeyboard
		if len(rows) <= rowIndex+1 || len(rows[rowIndex]) != 1 || len(rows[rowIndex+1]) != 1 ||
			rows[rowIndex][0].Text != wantLabel || rows[rowIndex][0].CallbackData == nil || *rows[rowIndex][0].CallbackData != "garden:harvestall" ||
			rows[rowIndex+1][0].Text != "🌱 一键种植" {
			t.Fatal("expected one-click harvest immediately above one-click planting", fields)
		}
		for _, cb := range []string{"garden:harvest:1", "garden:harvest:2"} {
			if gardenHasCallback(fields, cb) {
				t.Fatal("single-plot harvest displayed", fields)
			}
		}
	}
	checkHarvest(1, "🌾 一键收获 · 1 块")
	gardenTestMature(t)
	checkHarvest(1, "🌾 一键收获 · 2 块")
}

func TestGardenShopShowsWhySeedCannotBeBought(t *testing.T) {
	db := setupGardenProgressDB(t)
	cfg, _ := GardenSeedByKey("qingling")
	if err := db.Create(&model.GardenSeedPurchase{UserID: 1, SeedKey: cfg.Key, DayKey: storage.SignInDateKey(time.Now()), Quantity: cfg.DailyLimit}).Error; err != nil {
		t.Fatal(err)
	}
	text, markup := renderGardenSeedShop(1)
	if !strings.Contains(text, "今日额度已用完") || !strings.Contains(text, "还差 `40` 积分") {
		t.Fatal(text)
	}
	if gardenHasCallback(markup, "garden:buy:qingling") || gardenHasCallback(markup, "garden:buy:zijingzhi") || !gardenHasCallback(markup, "garden:buy:xuanyanshen") {
		t.Fatal(markup)
	}
}

func TestGardenRecipesShowMissingRequirements(t *testing.T) {
	db := setupGardenProgressDB(t)
	text, markup := renderGardenRecipes(1)
	if !strings.Contains(text, "参悟还差 `60` 积分") || gardenHasCallback(markup, "garden:recipebuy:douling") || !gardenHasCallback(markup, "garden:recipebuy:huiqi") {
		t.Fatal(text, markup)
	}
	if err := gardenBuyRecipe(1, "huiqi"); err != nil {
		t.Fatal(err)
	}
	text, markup = renderGardenRecipes(1)
	if !strings.Contains(text, "炼制还缺：") || !strings.Contains(text, "×8") || gardenHasCallback(markup, "garden:alchemy:huiqi") {
		t.Fatal(text, markup)
	}
	if err := GardenGrantInventoryInTx(db, 1, "回气草", 8); err != nil {
		t.Fatal(err)
	}
	if err := GardenGrantInventoryInTx(db, 1, "青灵叶", 5); err != nil {
		t.Fatal(err)
	}
	_, markup = renderGardenRecipes(1)
	if !gardenHasCallback(markup, "garden:alchemy:huiqi") {
		t.Fatal(markup)
	}
	if err := db.Model(&model.User{}).Where("telegram_id = ?", 1).UpdateColumn("points", 1).Error; err != nil {
		t.Fatal(err)
	}
	text, markup = renderGardenRecipes(1)
	if !strings.Contains(text, "炼制还缺：`2` 积分") || gardenHasCallback(markup, "garden:alchemy:huiqi") {
		t.Fatal(text, markup)
	}
}
