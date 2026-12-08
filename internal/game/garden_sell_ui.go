package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const gardenSellStep = "GARDEN_SELL_PICKER"
const gardenSellPrompt = "请回复这条消息，输入要回收的株数。"

type gardenSellPicker struct {
	Token       string
	SeedKey     string
	MessageID   int
	PromptID    int
	ExpiresAt   time.Time
	UrgentCount int
	UrgentPrice int
}

func gardenAfterHarvestMarkup(fields tgbotapi.InlineKeyboardMarkup) tgbotapi.InlineKeyboardMarkup {
	next := tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("去药铺回收", "garden:market"),
		tgbotapi.NewInlineKeyboardButtonData("留作炼丹", "garden:recipes"),
	)
	return tgbotapi.NewInlineKeyboardMarkup(append([][]tgbotapi.InlineKeyboardButton{next}, fields.InlineKeyboard...)...)
}

func LeaveGardenSellFlow(userID int64) {
	if value, ok := telegram.UserSessions.Load(userID); ok {
		session := value.(*telegram.SessionState)
		if session.GetStep() == gardenSellStep {
			session.SetStep("IDLE")
			session.SetTemp("garden_sell_picker", "")
		}
	}
}

func readGardenSellPicker(userID int64) (gardenSellPicker, bool) {
	var picker gardenSellPicker
	if value, ok := telegram.UserSessions.Load(userID); ok {
		session := value.(*telegram.SessionState)
		if session.GetStep() == gardenSellStep && json.Unmarshal([]byte(session.GetTemp("garden_sell_picker")), &picker) == nil {
			return picker, time.Now().Before(picker.ExpiresAt)
		}
	}
	return picker, false
}

func saveGardenSellPicker(userID int64, picker gardenSellPicker) {
	data, _ := json.Marshal(picker)
	session := telegram.GetSession(userID)
	session.SetTemp("garden_sell_picker", string(data))
	session.SetStep(gardenSellStep)
}

func showGardenSellPicker(bot *tgbotapi.BotAPI, userID int64, messageID int, cfg gardenSeedConfig, notice string) {
	inventory, err := gardenInventoryByNamesWithError(userID, []string{cfg.HerbName})
	if err != nil || inventory[cfg.HerbName] <= 0 {
		text, markup := renderGardenHerbMarket(userID)
		editGardenScreen(bot, userID, messageID, notice+text, markup)
		return
	}
	stock := inventory[cfg.HerbName]
	picker := gardenSellPicker{Token: security.GenerateRandomCode(16), SeedKey: cfg.Key, MessageID: messageID, ExpiresAt: time.Now().Add(15 * time.Minute)}
	basePrice := GardenHerbBaseSellPrice(cfg)
	var urgentLeft, urgentPrice int
	var quoteErr error
	text := notice + fmt.Sprintf("🏪 **【回收 %s】**\n\n持有：`%d` 株\n基础回收：`%d` 积分/株\n", textfmt.InventoryItemMarkdownName(cfg.HerbName), stock, basePrice)
	now := time.Now()
	if offer, ok := gardenTodayHerbMarketOfferMap(now)[cfg.Key]; ok && offer.Price > basePrice {
		var sales map[string]int
		sales, quoteErr = gardenTodayHerbMarketSalesWithError(userID, gardenHerbMarketDayKey(now))
		if quoteErr == nil {
			urgentLeft, urgentPrice = max(0, offer.Limit-sales[cfg.Key]), offer.Price
			text += fmt.Sprintf("急收价：`%d` 积分/株，还可按急收价回收 `%d` 株；超出部分按基础价。\n", urgentPrice, urgentLeft)
		} else {
			text += "急收额度暂不可读，无法预估到账。\n"
		}
	}
	text += "\n点击数量即回收，实际到账以结算时的价格和额度为准。"
	if urgentLeft > 0 && urgentLeft < stock {
		picker.UrgentCount, picker.UrgentPrice = urgentLeft, urgentPrice
		text += "\n急收单价变化或额度不足时，会先更新选项供你重新选择。"
	}
	quoteLabel := func(label string, count int) string {
		if quoteErr != nil {
			return label
		}
		return fmt.Sprintf("%s · 约 %d 分", label, gardenSalePoints(count, basePrice, min(count, urgentLeft), urgentPrice))
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	if stock > 1 {
		oneLabel := "回收 1 株"
		if urgentLeft == 1 {
			oneLabel += "（用完急收额度）"
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(gardenSellQuantityButton(picker.Token, 1, quoteLabel(oneLabel, 1))))
	}
	if urgentLeft > 1 && urgentLeft < stock {
		label := fmt.Sprintf("按急收价回收 %d 株", urgentLeft)
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(gardenSellQuantityButton(picker.Token, urgentLeft, quoteLabel(label, urgentLeft))))
	}
	allLabel := fmt.Sprintf("回收全部 · %d 株", stock)
	if stock == 1 {
		allLabel = "回收 1 株（全部）"
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(gardenSellQuantityButton(picker.Token, stock, quoteLabel(allLabel, stock))))
	if stock > 1 {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("自定义数量", "garden:sellcustom:"+picker.Token)))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("取消 · 返回药铺", "garden:market")))
	if err := tryEditGardenScreen(bot, userID, messageID, text, tgbotapi.NewInlineKeyboardMarkup(rows...)); err != nil {
		log.Printf("编辑药铺数量菜单失败: user=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
		telegram.SendPlainText(bot, userID, "数量菜单暂时无法打开，请重新进入药铺重试。")
		return
	}
	saveGardenSellPicker(userID, picker)
}

func gardenSalePoints(count, basePrice, urgentCount, urgentPrice int) int {
	return (count-urgentCount)*basePrice + urgentCount*urgentPrice
}

func gardenSellQuantityButton(token string, count int, label string) tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardButtonData(label, fmt.Sprintf("garden:sellconfirm:%s:%d", token, count))
}

func showGardenSaleResult(bot *tgbotapi.BotAPI, userID int64, messageID int, cfg gardenSeedConfig, sold, points int) {
	text, markup := renderGardenHerbMarket(userID)
	text = fmt.Sprintf("✅ 已回收 %s ×%d，到账 **%d 积分**。\n\n%s", textfmt.InventoryItemMarkdownName(cfg.HerbName), sold, points, text)
	if err := tryEditGardenScreen(bot, userID, messageID, text, markup); err != nil {
		log.Printf("回收完成后刷新药铺失败: user=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
		if telegram.IsTelegramMessageUnavailableForEdit(err) {
			sendGardenScreen(bot, userID, text, markup)
		} else {
			telegram.SendPlainText(bot, userID, fmt.Sprintf("✅ 已回收 %s ×%d，到账 %d 积分。原卡暂未更新，可返回药铺刷新。", cfg.HerbName, sold, points))
		}
	}
}

func sendGardenSellPrompt(bot *tgbotapi.BotAPI, userID int64, picker gardenSellPicker, cfg gardenSeedConfig, notice string) {
	inventory, err := gardenInventoryByNamesWithError(userID, []string{cfg.HerbName})
	if err != nil {
		telegram.SendPlainText(bot, userID, "暂时无法读取库存。请稍后重试。")
		return
	}
	stock := inventory[cfg.HerbName]
	if stock <= 0 {
		LeaveGardenSellFlow(userID)
		telegram.SendPlainText(bot, userID, "该药草已无可回收库存。")
		text, markup := renderGardenHerbMarket(userID)
		editGardenScreen(bot, userID, picker.MessageID, text, markup)
		return
	}
	prompt := tgbotapi.NewMessage(userID, fmt.Sprintf("%s\n%s当前持有 %d 株，可输入 1–%d 的整数。", gardenSellPrompt, notice, stock, stock))
	prompt.ReplyMarkup = tgbotapi.ForceReply{ForceReply: true}
	sent, err := bot.Send(prompt)
	if err != nil {
		log.Printf("发送药铺数量提示失败: user=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
		telegram.SendPlainText(bot, userID, "数量提示发送失败，本次未回收。请重新点击「自定义数量」，或选择快捷数量。")
		return
	}
	picker.PromptID = sent.MessageID
	saveGardenSellPicker(userID, picker)
}

func handleGardenSellCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, parts []string, userID int64, messageID int) {
	isCustom := parts[1] == "sellcustom"
	if (isCustom && len(parts) != 3) || (!isCustom && len(parts) != 4) {
		telegram.AnswerCallback(bot, cb.ID, "回收参数异常")
		return
	}
	picker, active := readGardenSellPicker(userID)
	if picker.Token != parts[2] || picker.MessageID != messageID || !active {
		telegram.AnswerCallback(bot, cb.ID, "此次选择已处理或失效，请从药铺重新选择。")
		return
	}
	cfg, ok := GardenSeedByKey(picker.SeedKey)
	if !ok {
		telegram.AnswerCallback(bot, cb.ID, "药草参数异常")
		return
	}
	if isCustom {
		telegram.AnswerCallback(bot, cb.ID, "")
		sendGardenSellPrompt(bot, userID, picker, cfg, "")
		return
	}
	count, err := strconv.Atoi(parts[3])
	if err != nil || count <= 0 {
		telegram.AnswerCallback(bot, cb.ID, "回收数量异常")
		return
	}
	var quotedUrgentPrice int
	if count == picker.UrgentCount {
		quotedUrgentPrice = picker.UrgentPrice
	}
	points, sold, err := gardenSellHerbQuantity(userID, cfg.Key, count, quotedUrgentPrice)
	LeaveGardenSellFlow(userID)
	if errors.Is(err, errGardenUrgentQuoteChanged) {
		telegram.AnswerCallback(bot, cb.ID, "急收价格或额度已变化，本次未回收。")
		showGardenSellPicker(bot, userID, messageID, cfg, "急收价格或额度已变化，本次未回收。请重新选择数量。\n\n")
		return
	}
	if err != nil {
		telegram.AnswerCallback(bot, cb.ID, GardenActionErrorText(err))
		text, markup := renderGardenHerbMarket(userID)
		editGardenScreen(bot, userID, messageID, text, markup)
		return
	}
	telegram.AnswerCallback(bot, cb.ID, fmt.Sprintf("药铺回收 +%d 积分", points))
	showGardenSaleResult(bot, userID, messageID, cfg, sold, points)
}

func HandleGardenSellReply(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil || !msg.Chat.IsPrivate() || msg.Chat.ID != msg.From.ID || textfmt.IsReservedBotInput(text) {
		return false
	}
	reply := msg.ReplyToMessage
	if reply == nil || reply.From == nil || reply.From.ID != bot.Self.ID ||
		(reply.Text != gardenSellPrompt && !strings.HasPrefix(reply.Text, gardenSellPrompt+"\n")) {
		return false
	}
	userID := msg.From.ID
	picker, active := readGardenSellPicker(userID)
	cfg, ok := GardenSeedByKey(picker.SeedKey)
	if !active || !ok || picker.PromptID != reply.MessageID {
		telegram.SendPlainText(bot, userID, "这条数量提示已失效，请从药铺重新选择。")
		return true
	}
	count, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || count <= 0 {
		telegram.SendPlainText(bot, userID, "回收数量必须是正整数，请回复原数量提示重试。")
		return true
	}
	points, sold, err := GardenSellHerbQuantity(userID, cfg.Key, count)
	if errors.Is(err, storage.ErrGardenHerbNotEnough) {
		sendGardenSellPrompt(bot, userID, picker, cfg, "输入的数量超过可回收库存。\n")
		return true
	}
	if err != nil {
		telegram.SendPlainText(bot, userID, GardenActionErrorText(err)+"，可回复原数量提示重试，或返回药铺刷新。")
		return true
	}
	LeaveGardenSellFlow(userID)
	showGardenSaleResult(bot, userID, picker.MessageID, cfg, sold, points)
	return true
}
