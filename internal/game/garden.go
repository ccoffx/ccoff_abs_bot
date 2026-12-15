package game

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	gardenMaxPlots                = 6
	gardenUnlockMajor             = 1
	gardenStatusGrowing           = "growing"
	gardenStatusHarvest           = "harvested"
	gardenCallbackPrefix          = "garden:"
	gardenMarketOfferMax          = 2
	gardenMaturityNoticeInterval  = 1 * time.Minute
	gardenMaturityNoticeBatchSize = 200
)

var gardenPlotCosts = map[int]int{
	1: 0,
	2: 20,
	3: 50,
	4: 100,
	5: 180,
	6: 300,
}

var errGardenPlotQuoteStale = errors.New("GARDEN_PLOT_QUOTE_STALE")

type gardenSeedConfig struct {
	Key          string
	SeedName     string
	HerbName     string
	Price        int
	GrowDuration time.Duration
	YieldMin     int
	YieldMax     int
	SellPrice    int
	DailyLimit   int
	Purchasable  bool
}

type gardenMaterial struct {
	ItemName string
	Quantity int
}

type gardenHerbMarketOffer struct {
	SeedKey  string
	HerbName string
	Price    int
	Limit    int
}

type gardenHerbEconomyConfig struct {
	MarketPriceMin int
	MarketPriceMax int
	MarketLimitMin int
	MarketLimitMax int
}

type GardenRecipeConfig struct {
	Key         string
	Name        string
	ProductName string
	UnlockPrice int
	AlchemyCost int
	Materials   []gardenMaterial
}

func gardenPointDescriptionName(name string) string {
	return textfmt.LotteryDisplayText(name, 80, "-")
}

func PillEffectSummary(itemName string) string {
	switch strings.TrimSpace(itemName) {
	case "回气丹":
		return "吞服后增加 1.0 小时丹药修为，本周最多 3 颗。"
	case "青灵养气丹":
		return "吞服后增加 3.0 小时丹药修为，本周最多 2 颗。"
	case "万载灵髓":
		return "吞服后增加 10.0 小时丹药修为，本月最多 1 颗。"
	case "凝元丹":
		return "斗师突破专用丹药，达到九星斗者后渡劫时自动消耗。"
	case "三纹清灵丹":
		return "大斗师突破专用丹药，达到九星斗师后渡劫时自动消耗。"
	case "斗灵丹":
		return "斗灵突破专用丹药，达到九星大斗师后渡劫时自动消耗。"
	case "皇极丹":
		return "斗王突破专用丹药，达到九星斗灵后渡劫时自动消耗。"
	default:
		return ""
	}
}

func PillEffectMarkdownLine(itemName string) string {
	if summary := PillEffectSummary(itemName); summary != "" {
		return "功效：" + textfmt.EscapeMarkdown(summary)
	}
	return ""
}

// 普通回收按株整数定价：低阶期望保本，高阶期望利润逐步提高至 5%。
var GardenSeeds = []gardenSeedConfig{
	{Key: "huiqicao", SeedName: "回气草种子", HerbName: "回气草", Price: 15, GrowDuration: 2 * time.Hour, YieldMin: 2, YieldMax: 4, SellPrice: 5, DailyLimit: 10, Purchasable: true},
	{Key: "qingling", SeedName: "青灵叶种子", HerbName: "青灵叶", Price: 25, GrowDuration: 4 * time.Hour, YieldMin: 2, YieldMax: 3, SellPrice: 10, DailyLimit: 8, Purchasable: true},
	{Key: "chiyang", SeedName: "赤阳花种子", HerbName: "赤阳花", Price: 40, GrowDuration: 6 * time.Hour, YieldMin: 1, YieldMax: 3, SellPrice: 20, DailyLimit: 6, Purchasable: true},
	{Key: "yueyingteng", SeedName: "月影藤种子", HerbName: "月影藤", Price: 60, GrowDuration: 8 * time.Hour, YieldMin: 1, YieldMax: 2, SellPrice: 41, DailyLimit: 4, Purchasable: true},
	{Key: "xuanyanshen", SeedName: "玄岩参种子", HerbName: "玄岩参", Price: 90, GrowDuration: 12 * time.Hour, YieldMin: 1, YieldMax: 2, SellPrice: 62, DailyLimit: 3, Purchasable: true},
	{Key: "zijingzhi", SeedName: "紫晶芝种子", HerbName: "紫晶芝", Price: 140, GrowDuration: 18 * time.Hour, YieldMin: 1, YieldMax: 1, SellPrice: 147, DailyLimit: 1, Purchasable: true},
	{Key: "longxue", SeedName: "龙血果种子", HerbName: "龙血果", Price: 0, GrowDuration: 24 * time.Hour, YieldMin: 1, YieldMax: 1, SellPrice: 80, DailyLimit: 0, Purchasable: false},
	{Key: "chixinlian", SeedName: "炽心莲种子", HerbName: "炽心莲", Price: 0, GrowDuration: 36 * time.Hour, YieldMin: 1, YieldMax: 1, SellPrice: 120, DailyLimit: 0, Purchasable: false},
}

var gardenHerbEconomy = map[string]gardenHerbEconomyConfig{
	"huiqicao":    {MarketPriceMin: 6, MarketPriceMax: 6, MarketLimitMin: 15, MarketLimitMax: 15},
	"qingling":    {MarketPriceMin: 11, MarketPriceMax: 11, MarketLimitMin: 12, MarketLimitMax: 12},
	"chiyang":     {MarketPriceMin: 21, MarketPriceMax: 22, MarketLimitMin: 8, MarketLimitMax: 8},
	"yueyingteng": {MarketPriceMin: 43, MarketPriceMax: 44, MarketLimitMin: 5, MarketLimitMax: 5},
	"xuanyanshen": {MarketPriceMin: 65, MarketPriceMax: 66, MarketLimitMin: 3, MarketLimitMax: 3},
	"zijingzhi":   {MarketPriceMin: 153, MarketPriceMax: 154, MarketLimitMin: 1, MarketLimitMax: 1},
}

var GardenRecipes = []GardenRecipeConfig{
	{Key: "huiqi", Name: "回气丹方", ProductName: "回气丹", UnlockPrice: 20, AlchemyCost: 3, Materials: []gardenMaterial{{ItemName: "回气草", Quantity: 8}, {ItemName: "青灵叶", Quantity: 5}}},
	{Key: "ningyuan", Name: "凝元丹方", ProductName: "凝元丹", UnlockPrice: 30, AlchemyCost: 5, Materials: []gardenMaterial{{ItemName: "回气草", Quantity: 3}, {ItemName: "赤阳花", Quantity: 1}}},
	{Key: "sanwenqingling", Name: "三纹清灵丹方", ProductName: "三纹清灵丹", UnlockPrice: 60, AlchemyCost: 8, Materials: []gardenMaterial{{ItemName: "赤阳花", Quantity: 2}, {ItemName: "月影藤", Quantity: 1}}},
	{Key: "qinglingyangqi", Name: "青灵养气丹方", ProductName: "青灵养气丹", UnlockPrice: 100, AlchemyCost: 30, Materials: []gardenMaterial{{ItemName: "青灵叶", Quantity: 6}, {ItemName: "玄岩参", Quantity: 1}, {ItemName: "紫晶芝", Quantity: 1}}},
	{Key: "douling", Name: "斗灵丹方", ProductName: "斗灵丹", UnlockPrice: 160, AlchemyCost: 25, Materials: []gardenMaterial{{ItemName: "玄岩参", Quantity: 2}, {ItemName: "紫晶芝", Quantity: 1}}},
	{Key: "huangji", Name: "皇极丹方", ProductName: "皇极丹", UnlockPrice: 280, AlchemyCost: 50, Materials: []gardenMaterial{{ItemName: "龙血果", Quantity: 1}, {ItemName: "炽心莲", Quantity: 1}, {ItemName: "紫晶芝", Quantity: 1}}},
}

func GardenSeedByKey(key string) (gardenSeedConfig, bool) {
	for _, cfg := range GardenSeeds {
		if cfg.Key == key {
			return cfg, true
		}
	}
	return gardenSeedConfig{}, false
}

func gardenSeedByHerbName(name string) (gardenSeedConfig, bool) {
	for _, cfg := range GardenSeeds {
		if cfg.HerbName == name {
			return cfg, true
		}
	}
	return gardenSeedConfig{}, false
}

func GardenHerbBaseSellPrice(cfg gardenSeedConfig) int {
	if cfg.SellPrice < 0 {
		return 0
	}
	return cfg.SellPrice
}

func gardenMarketScore(dayKey string, seedKey string, salt string) int {
	score := 0
	for _, ch := range dayKey + ":" + seedKey + ":" + salt {
		score = (score*131 + int(ch)) & 0x7fffffff
	}
	return score
}

func gardenHerbMarketPrice(cfg gardenSeedConfig, dayKey string) int {
	basePrice := GardenHerbBaseSellPrice(cfg)
	if basePrice <= 0 {
		return 0
	}
	if !cfg.Purchasable {
		return basePrice
	}

	economy, ok := gardenHerbEconomy[cfg.Key]
	if !ok {
		return basePrice + 1
	}
	minPrice := economy.MarketPriceMin
	maxPrice := economy.MarketPriceMax
	if maxPrice < minPrice {
		maxPrice = minPrice
	}
	price := minPrice
	if maxPrice > minPrice {
		price += gardenMarketScore(dayKey, cfg.Key, "price") % (maxPrice - minPrice + 1)
	}
	if price <= basePrice {
		return basePrice + 1
	}
	return price
}

func gardenHerbMarketLimit(cfg gardenSeedConfig, dayKey string) int {
	economy, ok := gardenHerbEconomy[cfg.Key]
	if !cfg.Purchasable || !ok {
		return 0
	}
	minLimit := economy.MarketLimitMin
	maxLimit := economy.MarketLimitMax
	if minLimit < 0 {
		minLimit = 0
	}
	if maxLimit < minLimit {
		maxLimit = minLimit
	}
	limit := minLimit
	if maxLimit > minLimit {
		limit += gardenMarketScore(dayKey, cfg.Key, "limit") % (maxLimit - minLimit + 1)
	}
	if cfg.DailyLimit > 0 {
		maxBySeed := cfg.DailyLimit * (cfg.YieldMin + cfg.YieldMax) / 2
		if maxBySeed > 0 && limit > maxBySeed {
			limit = maxBySeed
		}
	}
	return limit
}

func gardenHerbMarketDayKey(t time.Time) string {
	loc := time.FixedZone("CST", 8*3600)
	local := t.In(loc)
	if local.Hour() < 22 {
		local = local.AddDate(0, 0, -1)
	}
	return local.Format("2006-01-02")
}

func gardenTodayHerbMarketOffers(t time.Time) []gardenHerbMarketOffer {
	dayKey := gardenHerbMarketDayKey(t)
	candidates := make([]gardenSeedConfig, 0, len(GardenSeeds))
	for _, cfg := range GardenSeeds {
		if cfg.Purchasable && GardenHerbBaseSellPrice(cfg) > 0 {
			candidates = append(candidates, cfg)
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		left := gardenMarketScore(dayKey, candidates[i].Key, "pick")
		right := gardenMarketScore(dayKey, candidates[j].Key, "pick")
		if left == right {
			return candidates[i].Key < candidates[j].Key
		}
		return left > right
	})

	if len(candidates) > gardenMarketOfferMax {
		candidates = candidates[:gardenMarketOfferMax]
	}

	selected := make(map[string]gardenSeedConfig, len(candidates))
	for _, cfg := range candidates {
		selected[cfg.Key] = cfg
	}

	offers := make([]gardenHerbMarketOffer, 0, len(candidates))
	for _, cfg := range GardenSeeds {
		if _, ok := selected[cfg.Key]; !ok {
			continue
		}
		offers = append(offers, gardenHerbMarketOffer{
			SeedKey:  cfg.Key,
			HerbName: cfg.HerbName,
			Price:    gardenHerbMarketPrice(cfg, dayKey),
			Limit:    gardenHerbMarketLimit(cfg, dayKey),
		})
	}
	return offers
}

func gardenTodayHerbMarketOfferMap(t time.Time) map[string]gardenHerbMarketOffer {
	offers := gardenTodayHerbMarketOffers(t)
	result := make(map[string]gardenHerbMarketOffer, len(offers))
	for _, offer := range offers {
		result[offer.SeedKey] = offer
	}
	return result
}

func gardenRecipeByKey(key string) (GardenRecipeConfig, bool) {
	for _, cfg := range GardenRecipes {
		if cfg.Key == key {
			return cfg, true
		}
	}
	return GardenRecipeConfig{}, false
}

func HandleGardenEntry(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	if msg == nil || msg.From == nil || msg.Chat == nil {
		return
	}
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "道友的药园需静心打理，请私聊我进入药园。")
		return
	}
	LeaveGardenOpenFlow(msg.From.ID)
	if _, _, err := storage.EnsureUserWallet(msg.From); err != nil {
		log.Printf("⚠️ 药园钱包初始化失败: user=%d err=%s", msg.From.ID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, msg.Chat.ID, "❌ 钱包初始化失败，请稍后再试。")
		return
	}
	if ok, reason := ensureGardenAccessible(msg.From.ID); !ok {
		telegram.ReplyText(bot, msg.Chat.ID, reason)
		return
	}
	text, markup := renderGardenHome(msg.From.ID)
	sendGardenScreen(bot, msg.Chat.ID, text, markup)
}

func HandleGardenSellCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil || !strings.HasPrefix(text, "回收灵草") {
		return false
	}
	if !msg.Chat.IsPrivate() {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		telegram.SendPlainText(bot, msg.Chat.ID, "药铺回收涉及积分变动，请私聊我发送："+textfmt.Copyable("回收灵草 玄岩参 1"))
		return true
	}
	if _, _, err := storage.EnsureUserWallet(msg.From); err != nil {
		log.Printf("⚠️ 药铺回收钱包初始化失败: user=%d err=%s", msg.From.ID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, msg.Chat.ID, "❌ 钱包初始化失败，请稍后再试。")
		return true
	}
	if ok, reason := ensureGardenAccessible(msg.From.ID); !ok {
		telegram.ReplyText(bot, msg.Chat.ID, reason)
		return true
	}

	parts := strings.Fields(text)
	if len(parts) != 3 {
		telegram.ReplyText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("回收灵草 玄岩参 1")+"\n请填写要回收的具体数量。")
		return true
	}

	cfg, ok := gardenSeedByHerbName(parts[1])
	if !ok {
		telegram.ReplyText(bot, msg.Chat.ID, "未找到这种灵草，请检查名称。")
		return true
	}

	qty, err := strconv.Atoi(parts[2])
	if err != nil || qty <= 0 {
		telegram.ReplyText(bot, msg.Chat.ID, "回收数量必须是正整数，请发送："+textfmt.Copyable("回收灵草 玄岩参 1"))
		return true
	}

	points, soldQty, err := GardenSellHerbQuantity(msg.From.ID, cfg.Key, qty)
	if err != nil {
		telegram.ReplyText(bot, msg.Chat.ID, GardenActionErrorText(err))
		return true
	}
	telegram.ReplyText(bot, msg.Chat.ID, fmt.Sprintf("✅ 药铺回收【%s】x%d，获得 %d 积分。", textfmt.InventoryItemMarkdownName(cfg.HerbName), soldQty, points))
	return true
}

func HandleGardenCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if cb == nil || cb.From == nil || !strings.HasPrefix(cb.Data, gardenCallbackPrefix) {
		return false
	}
	if cb.Message == nil || cb.Message.Chat == nil {
		telegram.AnswerCallback(bot, cb.ID, "药园入口已失效，请重新发送“药园”")
		return true
	}
	if !cb.Message.Chat.IsPrivate() || cb.Message.Chat.ID != cb.From.ID {
		telegram.AnswerCallback(bot, cb.ID, "请私聊打理药园")
		return true
	}

	userID := cb.From.ID
	chatID := cb.Message.Chat.ID
	messageID := cb.Message.MessageID

	if _, _, err := storage.EnsureUserWallet(cb.From); err != nil {
		log.Printf("⚠️ 药园钱包初始化失败: user=%d err=%s", cb.From.ID, textfmt.FormatPlainError(err))
		telegram.AnswerCallback(bot, cb.ID, "钱包初始化失败")
		return true
	}

	if ok, reason := ensureGardenAccessible(userID); !ok {
		telegram.AnswerCallback(bot, cb.ID, "尚未开启药园")
		editGardenScreen(bot, chatID, messageID, reason, gardenBackHomeMarkup())
		return true
	}

	parts := strings.Split(cb.Data, ":")
	if len(parts) < 2 {
		telegram.AnswerCallback(bot, cb.ID, "未知药园操作")
		return true
	}
	if parts[1] != "sellcustom" && parts[1] != "sellconfirm" {
		LeaveGardenSellFlow(userID)
	}
	if parts[1] != "openconfirm" {
		LeaveGardenOpenFlow(userID)
	}

	switch parts[1] {
	case "home":
		telegram.AnswerCallback(bot, cb.ID, "已返回药园")
		text, markup := renderGardenHome(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "level":
		telegram.AnswerCallback(bot, cb.ID, "药园等级说明")
		text, markup := renderGardenLevels(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "fields":
		telegram.AnswerCallback(bot, cb.ID, "灵田已刷新")
		text, markup := renderGardenFields(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "open", "openconfirm":
		handleGardenOpenCallback(bot, cb, parts, userID, messageID)
	case "plantalllist":
		telegram.AnswerCallback(bot, cb.ID, "请选择批量种植的种子")
		text, markup := renderGardenPlantAllList(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "plantall":
		if len(parts) != 3 || parts[2] == "" {
			telegram.AnswerCallback(bot, cb.ID, "种植参数异常")
			return true
		}
		result, err := gardenPlantAll(userID, parts[2])
		if err != nil {
			telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
			text, markup := renderGardenPlantAllList(userID)
			editGardenScreen(bot, chatID, messageID, text, markup)
		} else {
			telegram.AnswerCallback(bot, cb.ID, "批量种植成功")
			text, markup := renderGardenFields(userID)
			editGardenScreen(bot, chatID, messageID, result.text()+"\n\n"+text, markup)
		}
	case "plantlist":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "灵田编号异常")
			return true
		}
		plotNo, err := strconv.Atoi(parts[2])
		if err != nil || plotNo <= 0 {
			telegram.AnswerCallback(bot, cb.ID, "灵田编号异常")
			return true
		}
		telegram.AnswerCallback(bot, cb.ID, "请选择种子")
		text, markup := renderGardenPlantList(userID, plotNo)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "plant":
		if len(parts) < 4 {
			telegram.AnswerCallback(bot, cb.ID, "种植参数异常")
			return true
		}
		plotNo, err := strconv.Atoi(parts[2])
		if err != nil || plotNo <= 0 {
			telegram.AnswerCallback(bot, cb.ID, "灵田编号异常")
			return true
		}
		if err := gardenPlantSeed(userID, plotNo, parts[3]); err != nil {
			telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
		} else {
			telegram.AnswerCallback(bot, cb.ID, "种植成功")
		}
		text, markup := renderGardenFields(userID)
		editGardenScreen(bot, chatID, messageID, text, markup)
	case "harvestall":
		result, err := gardenHarvestAll(userID)
		if err != nil {
			telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
		} else {
			telegram.AnswerCallback(bot, cb.ID, "收获成功")
		}
		text, markup := renderGardenFields(userID)
		if err == nil {
			text = result.text() + "\n\n" + text
			markup = gardenAfterHarvestMarkup(markup)
		}
		editGardenScreen(bot, chatID, messageID, text, markup)
	case "shop":
		telegram.AnswerCallback(bot, cb.ID, "种子商店已刷新")
		text, markup := renderGardenSeedShop(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "buy":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "种子参数异常")
			return true
		}
		err := gardenBuySeed(userID, parts[2])
		if err != nil {
			telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
		} else {
			telegram.AnswerCallback(bot, cb.ID, "种子已入袋")
		}
		text, markup := renderGardenSeedShop(userID)
		if err == nil {
			cfg, _ := GardenSeedByKey(parts[2])
			text = fmt.Sprintf("✅ 已购入 %s ×1，花费 `%d` 积分。\n\n", textfmt.InventoryItemMarkdownName(cfg.SeedName), cfg.Price) + text
		}
		editGardenScreen(bot, chatID, messageID, text, markup)
	case "herbs":
		telegram.AnswerCallback(bot, cb.ID, "草药背包已刷新")
		text, markup := renderGardenHerbs(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "market":
		telegram.AnswerCallback(bot, cb.ID, "药铺回收已刷新")
		text, markup := renderGardenHerbMarket(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "sellone":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "药草参数异常")
			return true
		}
		cfg, ok := GardenSeedByKey(parts[2])
		if !ok {
			telegram.AnswerCallback(bot, cb.ID, "药草参数异常")
			return true
		}
		points, sold, err := GardenSellHerbQuantity(userID, cfg.Key, 1)
		if err != nil {
			telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
			text, markup := renderGardenHerbMarket(userID)
			editGardenScreen(bot, chatID, messageID, text, markup)
		} else {
			telegram.AnswerCallback(bot, cb.ID, fmt.Sprintf("药铺回收 +%d 积分", points))
			showGardenSaleResult(bot, userID, messageID, cfg, sold, points)
		}
	case "sellqty":
		if len(parts) != 3 {
			telegram.AnswerCallback(bot, cb.ID, "药草参数异常")
			return true
		}
		cfg, ok := GardenSeedByKey(parts[2])
		if !ok {
			telegram.AnswerCallback(bot, cb.ID, "药草参数异常")
			return true
		}
		telegram.AnswerCallback(bot, cb.ID, "请选择回收数量")
		showGardenSellPicker(bot, userID, messageID, cfg, "")
	case "sellcustom", "sellconfirm":
		handleGardenSellCallback(bot, cb, parts, userID, messageID)
	case "recipes":
		telegram.AnswerCallback(bot, cb.ID, "丹方已刷新")
		text, markup := renderGardenRecipes(userID)
		telegram.RefreshMenuPanel(bot, chatID, messageID, text, markup)
	case "recipebuy":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "丹方参数异常")
			return true
		}
		if err := gardenBuyRecipe(userID, parts[2]); err != nil {
			telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
		} else {
			telegram.AnswerCallback(bot, cb.ID, "丹方已参悟")
		}
		text, markup := renderGardenRecipes(userID)
		editGardenScreen(bot, chatID, messageID, text, markup)
	case "alchemy":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "丹方参数异常")
			return true
		}
		product, err := gardenAlchemy(userID, parts[2])
		if err != nil {
			telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
		} else {
			telegram.AnswerCallback(bot, cb.ID, product+" 炼成")
		}
		text, markup := renderGardenRecipes(userID)
		if err == nil {
			cfg, _ := gardenRecipeByKey(parts[2])
			text = fmt.Sprintf("✅ 炼成 %s ×1，花费 `%d` 积分。\n\n", textfmt.InventoryItemMarkdownName(product), cfg.AlchemyCost) + text
		}
		editGardenScreen(bot, chatID, messageID, text, markup)
	default:
		telegram.AnswerCallback(bot, cb.ID, "未知药园操作")
	}
	return true
}
