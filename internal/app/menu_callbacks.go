package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	menuCallbackPrefix = "menu:"
	shopCallbackPrefix = "shop:"
)

func treasureShopPointDescriptionName(name string) string {
	return textfmt.LotteryDisplayText(name, 80, "-")
}

func handleMenuEntry(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil {
		return false
	}

	key := ""
	switch text {
	case "📋 我的档案":
		key = "profile"
	case "📆 每日修行":
		key = "daily"
	case "🏪 聚宝斋", "聚宝斋":
		if !msg.Chat.IsPrivate() {
			telegram.SendPlainText(bot, msg.Chat.ID, "聚宝斋需私聊交易，请私聊我进入。")
			return true
		}
		telegram.ClearSession(msg.From.ID)
		showTreasureShopHome(bot, msg.From, msg.Chat.ID)
		return true
	case "📿 斗气":
		key = "cultivation"
	case "🏯 宗门":
		key = "sect"
	case "🎮 活动":
		key = "activity"
	case "📚 求书中心":
		key = "book"
	case "🧾 资产交易":
		key = "assets"
	case "⚙️ 账号服务":
		key = "account"
	default:
		return false
	}

	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "请私聊我打开功能菜单。")
		return true
	}

	telegram.ClearSession(msg.From.ID)
	textOut, markup := renderFeatureMenu(key, msg.From.ID)
	sendMenuPanel(bot, msg.Chat.ID, textOut, markup)
	return true
}

func handleMenuCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if cb == nil || cb.From == nil {
		return false
	}
	if handleNicknameCallback(bot, cb) {
		return true
	}
	if strings.HasPrefix(cb.Data, shopCallbackPrefix) {
		handleShopCallback(bot, cb)
		return true
	}
	if !strings.HasPrefix(cb.Data, menuCallbackPrefix) {
		return false
	}
	if cb.Message == nil || cb.Message.Chat == nil {
		telegram.AnswerCallback(bot, cb.ID, "菜单已失效，请重新打开。")
		return true
	}
	if !cb.Message.Chat.IsPrivate() {
		telegram.AnswerCallback(bot, cb.ID, "请私聊我使用菜单。")
		return true
	}
	if cb.Message.Chat.ID == cb.From.ID {
		clearGroupAdminSession(cb.From.ID)
	}

	parts := strings.Split(cb.Data, ":")
	if len(parts) < 2 {
		telegram.AnswerCallback(bot, cb.ID, "未知菜单。")
		return true
	}

	switch parts[1] {
	case "home":
		telegram.AnswerCallback(bot, cb.ID, "已返回主菜单")
		telegram.SendUserMainMenu(bot, cb.Message.Chat.ID, "✅ 已为您切换至主菜单：")
	case "cmd":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "未知指令。")
			return true
		}
		command, ok := menuCommandText(parts[2])
		if !ok {
			telegram.AnswerCallback(bot, cb.ID, "未知指令。")
			return true
		}
		telegram.AnswerCallback(bot, cb.ID, "已执行")
		dispatchMenuCommand(bot, cb, command)
	case "tip":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "请前往群内操作。")
			return true
		}
		telegram.AnswerCallback(bot, cb.ID, "请前往群内操作")
		tip := "请前往官方群内发送对应指令。"
		if parts[2] == "treasure" {
			tip = "🗺 群内寻宝是限时积分小游戏。请在群内发送 发起寻宝，再点击原藏宝图下方的宝箱按钮参与。每箱消耗 2 积分，每局含 10 分大奖，另有 0、1、2 分奖励，每人每局限开一次，结果在结算后统一揭晓。仅 10 分宝箱有1%概率额外开出未认主异火，需满足异火领取资格且池中有余火。每天不限局数，结算后可立即发起下一局。"
		}
		if parts[2] == "fate" {
			tip = activity.FateTip
		}
		if parts[2] == "duel" {
			tip = activity.DuelTip
		}
		if parts[2] == "tribulation" {
			tip = "⚡ 请在群内发送「猜阵」。30 秒内选阴阳阵入场，每人 5 积分，选定后不能修改，倒计时结束直接开奖。不限人数，每人胜负概率各 50%，成功到账 10 分（净赚 5 分），失败亏 5 分。"
		}
		telegram.SendPlainText(bot, cb.Message.Chat.ID, tip)
	default:
		textOut, markup := renderFeatureMenu(parts[1], cb.From.ID)
		telegram.AnswerCallback(bot, cb.ID, "已切换")
		telegram.RefreshMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, textOut, markup)
	}

	return true
}

func handleShopCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) {
	if cb.Message == nil || cb.Message.Chat == nil {
		telegram.AnswerCallback(bot, cb.ID, "聚宝斋入口已失效，请重新打开。")
		return
	}
	if !cb.Message.Chat.IsPrivate() {
		telegram.AnswerCallback(bot, cb.ID, "聚宝斋需私聊交易。")
		return
	}
	if cb.Message.Chat.ID == cb.From.ID {
		clearGroupAdminSession(cb.From.ID)
	}

	parts := strings.Split(cb.Data, ":")
	if len(parts) < 2 {
		telegram.AnswerCallback(bot, cb.ID, "未知聚宝斋操作。")
		return
	}

	switch parts[1] {
	case "treasure", "treasure_prepare", "treasure_confirm":
		game.HandleCultivationTreasureShopCallback(bot, cb, parts)
	case "home":
		telegram.AnswerCallback(bot, cb.ID, "已返回聚宝斋")
		textOut, markup := renderTreasureShopHome(cb.From.ID)
		telegram.RefreshMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, textOut, markup)
	case "items":
		telegram.AnswerCallback(bot, cb.ID, "丹药奇珍已刷新")
		textOut, markup := renderTreasureShopItems(cb.From.ID)
		telegram.RefreshMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, textOut, markup)
	case "bag":
		telegram.AnswerCallback(bot, cb.ID, "乾坤袋已刷新")
		textOut, markup := renderTreasureBag(cb.From.ID)
		telegram.RefreshMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, textOut, markup)
	case "use":
		telegram.AnswerCallback(bot, cb.ID, "已打开乾坤袋")
		dispatchMenuCommand(bot, cb, "乾坤袋")
	case "item":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "未知商品。")
			return
		}
		item, ok := treasureShopItemByID(parts[2])
		if !ok {
			telegram.AnswerCallback(bot, cb.ID, "未知商品。")
			return
		}
		telegram.AnswerCallback(bot, cb.ID, "请确认购买")
		textOut := treasureShopBuyConfirmMarkdownText(item)
		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("确认购买", "shop:confirm:"+item.ID),
				tgbotapi.NewInlineKeyboardButtonData("返回货架", "shop:items"),
			),
		)
		telegram.EditMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, textOut, markup)
	case "confirm":
		if len(parts) < 3 {
			telegram.AnswerCallback(bot, cb.ID, "未知商品。")
			return
		}
		item, ok := treasureShopItemByID(parts[2])
		if !ok {
			telegram.AnswerCallback(bot, cb.ID, "未知商品。")
			return
		}
		if err := purchaseTreasureShopItem(cb.From.ID, item.Name, item.Price); err != nil {
			if errors.Is(err, storage.ErrInsufficientPoints) {
				telegram.AnswerCallback(bot, cb.ID, "积分不足")
				telegram.EditMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, "❌ 您的积分不足，购买失败。", telegram.TreasureShopBackMarkup())
			} else {
				log.Printf("⚠️ 聚宝斋按钮购买失败: user=%d item=%s price=%d err=%s", cb.From.ID, textfmt.FormatPlainValue(item.Name), item.Price, textfmt.FormatPlainError(err))
				telegram.AnswerCallback(bot, cb.ID, "交易失败")
				telegram.EditMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, "❌ 交易异常，购买失败，请稍后再试。", telegram.TreasureShopBackMarkup())
			}
			return
		}
		telegram.ClearSession(cb.From.ID)
		telegram.AnswerCallback(bot, cb.ID, "购买成功")
		textOut := treasureShopBuySuccessMarkdownText(item.Name)
		telegram.EditMenuPanel(bot, cb.Message.Chat.ID, cb.Message.MessageID, textOut, telegram.TreasureShopBackMarkup())
	default:
		telegram.AnswerCallback(bot, cb.ID, "未知聚宝斋操作。")
	}
}

func renderFeatureMenu(key string, userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	switch key {
	case "profile":
		return "📋 **【我的档案】**", menuMarkup(
			menuCmdRow("👤 我的信息", "profile"),
			tgbotapi.NewInlineKeyboardRow(nicknameButton("🏷 群内昵称", "home")),
			menuCmdRow("🏅 我的称号", "titles"),
			menuCmdRow("📊 听书报告", "report"),
			menuCmdRow("📒 我的流水", "flow"),
			menuBackRow(),
		)
	case "daily":
		return "📆 **【每日修行】**", menuMarkup(
			menuCmdRow("📆 每日签到", "signin"),
			menuCmdRow("🌅 刷新今日净修为", "refresh_my_daily_stat"),
			menuCmdRow("📊 听书报告", "report"),
			menuCmdRow("🌊 天道奖池", "fusion"),
			menuCmdRow("🏆 财富榜", "wealth"),
			menuBackRow(),
		)
	case "cultivation":
		return "📿 **【斗气】**", menuMarkup(
			menuCmdRow("👤 斗气档案", "profile"),
			menuCmdRow("⚡ 突破", "breakthrough"),
			menuCmdRow("📈 斗气榜", "cultivation_rank"),
			menuBackRow(),
		)
	case "sect":
		rows := [][]tgbotapi.InlineKeyboardButton{
			menuCmdRow("🏯 我的宗门", "my_sect"),
			menuCmdRow("🏆 宗门排行", "sect_rank"),
			menuCmdRow("👥 宗门成员", "sect_members"),
			menuCmdRow("📜 宗门任务", "sect_tasks"),
			menuCmdRow("📝 我的宗门任务", "my_sect_tasks"),
			menuCmdRow("🎁 领取任务奖励", "sect_claim"),
			menuCmdRow("📊 宗门贡献榜", "sect_contrib"),
			menuCmdRow("🏅 宗门周榜", "sect_weekly"),
			menuCmdRow("🛒 宗门商店", "sect_shop"),
			menuCmdRow("🛠 宗门科技", "sect_tech"),
			menuCmdRow("🎁 宗门抽奖", "sect_lottery"),
			menuCmdRow("⛰ 宗门秘境", "sect_realm"),
			menuCmdRow("📣 宗门喇叭", "sect_horn"),
			menuCmdRow("🌍 世界喇叭", "world_horn"),
			menuBackRow(),
		}
		return "🏯 **【宗门】**\n\n" + game.SectOwnerCultivationPerkText + "\n发送 `创建宗门 名称`，开创自己的宗门。", menuMarkup(rows...)
	case "activity":
		return "🎮 **【活动】**", menuMarkup(
			menuCmdRow("🐉 世界Boss", "world_boss"),
			menuCmdRow("📍 Boss状态", "boss_status"),
			menuCmdRow("⚔️ 参加Boss", "join_boss"),
			menuCmdRow("🏆 Boss排行", "boss_rank"),
			menuCmdRow("📜 Boss明细", "boss_detail"),
			menuCmdRow("🎲 积分抽奖", "lottery"),
			menuTipRow("🗺 群内寻宝（积分小游戏）", "treasure"),
			menuTipRow("🎲 天命对决（5积分）", "fate"),
			menuTipRow("⚔️ 三招定乾坤（5～20积分）", "duel"),
			menuTipRow("⚡ 天雷猜阵（5积分）", "tribulation"),
			menuBackRow(),
		)
	case "book":
		rows := [][]tgbotapi.InlineKeyboardButton{
			menuCmdRow("📚 提交求书", "book_new"),
			menuCmdRow("📋 我的求书", "book_mine"),
		}
		if books.IsBookRequestAdmin(userID) {
			rows = append(rows,
				menuCmdRow("📚 待处理求书", "book_pending"),
				menuCmdRow("📎 我的处理工单", "book_handling"),
			)
		}
		rows = append(rows, menuBackRow())
		return "📚 **【求书中心】**", menuMarkup(rows...)
	case "assets":
		return "🧾 **【资产交易】**", menuMarkup(
			menuCmdRow("📒 我的流水", "flow"),
			menuCmdRow("🛒 交易行", "marketplace"),
			menuCmdRow("📦 我的购买", "market_orders"),
			menuCmdRow("🧾 订单/举报帮助", "market_help"),
			menuCmdRow("🏷 上架商品", "market_sell"),
			menuCmdRow("♻️ 卡密回收", "code_cashout"),
			menuCmdRow("🪙 积分兑换", "exchange"),
			menuCmdRow("🎁 权益盲盒（续期卡/邀请码）", "blind_box"),
			menuCmdRow("🧧 制作积分红包", "red_packet"),
			menuBackRow(),
		)
	case "account":
		return "⚙️ **【账号服务】**", menuMarkup(
			menuCmdRow("📝 注册账户", "register"),
			menuCmdRow("🔗 绑定账号", "bind"),
			menuCmdRow("🎫 使用邀请码", "invite"),
			menuCmdRow("💳 使用续期卡", "renew"),
			menuCmdRow("🏳️ 兑换白名单", "whitelist_card"),
			menuCmdRow("🌐 获取线路", "lines"),
			menuNavRow("🛡 账户安全", "security"),
			menuBackRow(),
		)
	case "security":
		var userCount int64
		if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", userID).Count(&userCount).Error; err != nil {
			log.Printf("⚠️ 查询账户安全本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			return "❌ 账户安全状态暂时无法读取，请稍后再试。", menuMarkup(
				menuNavRow("返回账号服务", "account"),
				menuBackRow(),
			)
		}
		if userCount == 0 {
			return "⚠️ 您还未绑定账户。", menuMarkup(
				menuNavRow("返回账号服务", "account"),
				menuBackRow(),
			)
		}

		return "🛡️ **【账户安全】**", menuMarkup(
			menuCmdRow("🆔 修改用户名", "change_username"),
			menuCmdRow("🔐 修改密码", "password"),
			menuCmdRow("🔄 仅解绑不删号", "unbind"),
			menuCmdRow("🗑 删号注销", "delete_account"),
			menuNavRow("返回账号服务", "account"),
			menuBackRow(),
		)
	default:
		return "请选择功能。", menuMarkup(menuBackRow())
	}
}

func renderTreasureShopHome(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	points := 0
	pointsAvailable := true
	var u model.User
	if err := storage.DB.Select("points").Where("telegram_id = ?", userID).First(&u).Error; err == nil {
		points = u.Points
	} else {
		pointsAvailable = false
		log.Printf("⚠️ 聚宝斋钱包读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}

	var itemCount int64
	itemCountAvailable := true
	if err := storage.DB.Model(&model.Inventory{}).Where("user_id = ? AND quantity > 0", userID).Count(&itemCount).Error; err != nil {
		itemCountAvailable = false
		log.Printf("⚠️ 查询聚宝斋乾坤袋数量失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}

	text := treasureShopHomeMarkdownText(points, pointsAvailable, itemCount, itemCountAvailable)
	return text, tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("丹药奇珍", "shop:items"),
			tgbotapi.NewInlineKeyboardButtonData("我的乾坤袋", "shop:bag"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("吞服丹药", "shop:use"),
			tgbotapi.NewInlineKeyboardButtonData("突破材料", "shop:treasure"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("返回主菜单", "menu:home"),
		),
	)
}

func treasureShopHomeMarkdownText(points int, pointsAvailable bool, itemCount int64, itemCountAvailable bool) string {
	pointsText := game.GardenCountText(int64(points), pointsAvailable)
	itemCountText := game.GardenCountText(itemCount, itemCountAvailable)
	if overview := treasureShopEffectOverviewMarkdownText(); overview != "" {
		return fmt.Sprintf("🏪 **【聚宝斋】**\n\n可用积分：`%s`\n乾坤袋物品：`%s` 种\n\n📌 **丹药功效速览**\n%s\n\n点击【丹药奇珍】可查看价格并购买。", pointsText, itemCountText, overview)
	}
	return fmt.Sprintf("🏪 **【聚宝斋】**\n\n可用积分：`%s`\n乾坤袋物品：`%s` 种\n\n丹药奇珍会标注简要功效，购买前可先确认用途。", pointsText, itemCountText)
}

func treasureShopEffectOverviewMarkdownText() string {
	var b strings.Builder
	for _, item := range game.TreasureShopItems {
		if summary := game.PillEffectSummary(item.Name); summary != "" {
			b.WriteString(fmt.Sprintf("- **%s**：%s\n", textfmt.InventoryItemMarkdownName(item.Name), textfmt.EscapeMarkdown(summary)))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func renderTreasureShopItems(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	points := 0
	pointsAvailable := true
	var u model.User
	if err := storage.DB.Select("points").Where("telegram_id = ?", userID).First(&u).Error; err == nil {
		points = u.Points
	} else {
		pointsAvailable = false
		log.Printf("⚠️ 聚宝斋货架钱包读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}
	pointsText := game.GardenCountText(int64(points), pointsAvailable)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("📜 **【聚宝斋·天地奇珍】**\n\n当前积分：`%s`\n\n", pointsText))
	rows := make([][]tgbotapi.InlineKeyboardButton, 0, len(game.TreasureShopItems)+1)
	for _, item := range game.TreasureShopItems {
		b.WriteString(treasureShopItemMarkdownText(item))
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(treasureShopItemButtonLabel(item), "shop:item:"+item.ID),
		))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("返回聚宝斋", "shop:home"),
	))
	return b.String(), tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func treasureShopItemMarkdownText(item game.TreasureShopItem) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("[%s] %s：`%d` 积分\n", item.ID, textfmt.InventoryItemMarkdownName(item.Name), item.Price))
	if effectLine := game.PillEffectMarkdownLine(item.Name); effectLine != "" {
		b.WriteString(effectLine)
		b.WriteString("\n")
	}
	return b.String()
}

func treasureShopItemButtonLabel(item game.TreasureShopItem) string {
	if badge := treasureShopItemEffectBadge(item.Name); badge != "" {
		return fmt.Sprintf("%s（%d｜%s）", item.Name, item.Price, badge)
	}
	return fmt.Sprintf("%s（%d）", item.Name, item.Price)
}

func treasureShopItemEffectBadge(itemName string) string {
	switch strings.TrimSpace(itemName) {
	case "回气丹":
		return "修为+1.0h"
	case "青灵养气丹":
		return "修为+3.0h"
	case "万载灵髓":
		return "修为+10.0h"
	case "凝元丹", "三纹清灵丹", "斗灵丹", "皇极丹":
		return "自动破境"
	default:
		return ""
	}
}

func treasureShopBuyConfirmMarkdownText(item game.TreasureShopItem) string {
	effectLine := game.PillEffectMarkdownLine(item.Name)
	if effectLine != "" {
		effectLine += "\n"
	}
	return fmt.Sprintf("🏪 **【聚宝斋】**\n\n道友将购入：**【%s】**\n%s消耗积分：`%d`\n\n请确认是否购买。", textfmt.InventoryItemMarkdownName(item.Name), effectLine, item.Price)
}

func treasureShopBuySuccessMarkdownText(itemName string) string {
	effectLine := game.PillEffectMarkdownLine(itemName)
	if effectLine != "" {
		effectLine = "\n" + effectLine
	}
	return fmt.Sprintf("🎉 **购买成功！**\n\n您已获得 **【%s】**，已放入【🎒 我的乾坤袋】中。%s", textfmt.InventoryItemMarkdownName(itemName), effectLine)
}

func renderTreasureBag(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	var inv []model.Inventory
	if err := storage.DB.Where("user_id = ? AND quantity > 0", userID).Order("item_name asc").Find(&inv).Error; err != nil {
		log.Printf("⚠️ 读取聚宝斋乾坤袋失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		return "❌ 乾坤袋读取失败，请稍后再试。", telegram.TreasureShopBackMarkup()
	}
	if len(inv) == 0 {
		return "🎒 **【我的乾坤袋】**\n\n里面空空如也。", telegram.TreasureShopBackMarkup()
	}

	var b strings.Builder
	b.WriteString("🎒 **【我的乾坤袋】**\n\n")
	for _, item := range inv {
		b.WriteString(fmt.Sprintf("- **%s** x `%d`\n", textfmt.InventoryItemMarkdownName(item.ItemName), item.Quantity))
		if effectLine := game.PillEffectMarkdownLine(item.ItemName); effectLine != "" {
			b.WriteString("  " + effectLine + "\n")
		}
	}
	return b.String(), telegram.TreasureShopBackMarkup()
}

func showTreasureShopHome(bot *tgbotapi.BotAPI, tgUser *tgbotapi.User, chatID int64) {
	if tgUser == nil {
		return
	}
	if _, _, err := storage.EnsureUserWallet(tgUser); err != nil {
		log.Printf("⚠️ 聚宝斋钱包初始化失败: user=%d err=%s", tgUser.ID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 钱包初始化失败，请稍后再试。")
		return
	}
	text, markup := renderTreasureShopHome(tgUser.ID)
	sendMenuPanel(bot, chatID, text, markup)
}

func treasureShopItemByID(id string) (game.TreasureShopItem, bool) {
	for _, item := range game.TreasureShopItems {
		if item.ID == id {
			return item, true
		}
	}
	return game.TreasureShopItem{}, false
}

func purchaseTreasureShopItem(userID int64, itemName string, price int) error {
	itemName = strings.TrimSpace(itemName)
	if userID == 0 || itemName == "" || price <= 0 {
		return fmt.Errorf("INVALID_SHOP_PURCHASE")
	}

	return storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := storage.ApplyPointDeltaInTx(
			tx,
			userID,
			-price,
			"shop_buy_item",
			fmt.Sprintf("购买【%s】，消耗 %d 积分", treasureShopPointDescriptionName(itemName), price),
			"shop",
			itemName,
		); err != nil {
			if errors.Is(err, storage.ErrPointsNotEnough) {
				return storage.ErrInsufficientPoints
			}
			return err
		}

		res := tx.Clauses(game.InventoryQuantityUpsertClause(1)).Create(&model.Inventory{
			UserID:   userID,
			ItemName: itemName,
			Quantity: 1,
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SHOP_INVENTORY_GRANT_MISSED")
		}

		return nil
	})
}

func menuCommandText(key string) (string, bool) {
	commands := map[string]string{
		"profile":               "我的信息",
		"titles":                "我的称号",
		"report":                "听书报告",
		"flow":                  "我的流水",
		"signin":                "每日签到",
		"refresh_my_daily_stat": "刷新我的今日净修为",
		"fusion":                "天道奖池",
		"wealth":                "财富榜",
		"breakthrough":          "突破",
		"cultivation_rank":      "斗气榜",
		"my_sect":               "我的宗门",
		"sect_rank":             "宗门排行",
		"sect_members":          "宗门成员",
		"sect_tasks":            "宗门任务",
		"my_sect_tasks":         "我的宗门任务",
		"sect_claim":            "领取宗门任务奖励",
		"sect_contrib":          "宗门贡献榜",
		"sect_weekly":           "宗门周榜",
		"sect_shop":             "宗门商店",
		"sect_tech":             "宗门科技",
		"sect_lottery":          "宗门抽奖",
		"sect_realm":            "宗门秘境",
		"sect_horn":             "宗门喇叭",
		"world_horn":            "世界喇叭",
		"world_boss":            "世界Boss",
		"boss_status":           "Boss状态",
		"join_boss":             "参加Boss",
		"boss_rank":             "Boss排行",
		"boss_detail":           "Boss明细",
		"lottery":               "积分抽奖",
		"book_new":              "📚 求书",
		"book_mine":             "📋 我的求书",
		"book_pending":          "📚 待处理求书",
		"book_handling":         "我的处理工单",
		"exchange":              "积分兑换",
		"marketplace":           "交易行",
		"market_orders":         "我的购买",
		"market_help":           "交易行帮助",
		"market_sell":           "上架商品",
		"code_cashout":          "卡密回收",
		"blind_box":             "权益盲盒",
		"fire_seek_one":         "异火寻缘 1",
		"fire_seek_ten":         "异火寻缘 10",
		"fire_scroll_buy":       "购买焚诀 1",
		"fire_scroll_merge":     "合成焚诀",
		"red_packet":            "制作积分红包",
		"register":              "注册",
		"bind":                  "绑定",
		"invite":                "邀请码",
		"renew":                 "续期卡",
		"whitelist_card":        "兑换白名单",
		"lines":                 "获取线路",
		"security":              "安全",
		"change_username":       "修改用户名",
		"password":              "修改密码",
		"unbind":                "仅解绑不删号",
		"delete_account":        "删号注销",
	}
	command, ok := commands[key]
	return command, ok
}

func dispatchMenuCommand(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, command string) {
	if cb == nil || cb.Message == nil || cb.Message.Chat == nil || cb.From == nil {
		return
	}
	if command != bookRequestPriceCommand {
		telegram.ClearSession(cb.From.ID)
	}
	msg := &tgbotapi.Message{
		MessageID: cb.Message.MessageID,
		From:      cb.From,
		Chat:      cb.Message.Chat,
		Text:      command,
	}
	// Only called after handleQueuedCallback has admitted this user.
	processInteractiveMessage(bot, msg, true)
}

func menuMarkup(rows ...[]tgbotapi.InlineKeyboardButton) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func menuCmdRow(label string, key string) []tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(label, "menu:cmd:"+key))
}

func menuNavRow(label string, key string) []tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(label, "menu:"+key))
}

func menuTipRow(label string, key string) []tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(label, "menu:tip:"+key))
}

func menuBackRow() []tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("返回主菜单", "menu:home"))
}

func sendMenuPanel(bot *tgbotapi.BotAPI, chatID int64, text string, markup tgbotapi.InlineKeyboardMarkup) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "Markdown"
	msg.ReplyMarkup = markup
	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("发送二级菜单失败: chat=%d err=%s", chatID, textfmt.FormatTelegramSendError(err))
	}
}

func treasureShopItemFromText(text string) (game.TreasureShopItem, bool) {
	id := strings.TrimSpace(text)
	if _, err := strconv.Atoi(id); err != nil {
		return game.TreasureShopItem{}, false
	}
	return treasureShopItemByID(id)
}
