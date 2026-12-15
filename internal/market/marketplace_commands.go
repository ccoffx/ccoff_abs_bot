package market

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func HandleMarketplaceCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil {
		return false
	}

	trimmed := strings.TrimSpace(text)
	waitingMarket := session != nil && strings.HasPrefix(session.GetStep(), "WAITING_MARKET_")
	if handleSpiritFireListingCommand(bot, msg, trimmed) {
		return true
	}
	if trimmed == "" {
		return false
	}

	if msg.Chat.IsPrivate() && waitingMarket {
		handleMarketplaceStep(bot, msg, trimmed, session)
		return true
	}

	if !isMarketplaceCommand(trimmed) {
		return false
	}

	if !msg.Chat.IsPrivate() {
		switch {
		case isMarketplaceListCommand(trimmed) || hasMarketplaceCommandPrefix(trimmed, "交易行详情"):
			telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
			handleMarketplacePublicCommand(bot, msg, trimmed)
		default:
			telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
			telegram.SendPlainText(bot, msg.Chat.ID, "交易行上架、购买和卡密交付请私聊 Bot 执行。")
		}
		return true
	}

	handleMarketplacePrivateCommand(bot, msg, trimmed, session)
	return true
}

func isMarketplaceCommand(text string) bool {
	return isMarketplaceListCommand(text) ||
		text == "交易行帮助" ||
		text == "我的交易行" ||
		text == "我的购买" ||
		text == "我的订单" ||
		text == "上架商品" ||
		hasMarketplaceCommandPrefix(text, "交易行订单") ||
		hasMarketplaceCommandPrefix(text, "查交易订单") ||
		hasMarketplaceCommandPrefix(text, "强制下架商品") ||
		hasMarketplaceCommandPrefix(text, "举报订单") ||
		hasMarketplaceCommandPrefix(text, "购买商品") ||
		hasMarketplaceCommandPrefix(text, "下架商品") ||
		hasMarketplaceCommandPrefix(text, "交易行详情")
}

func isMarketplaceListCommand(text string) bool {
	return hasMarketplaceCommandPrefix(text, "交易行") ||
		hasMarketplaceCommandPrefix(text, "交易行列表")
}

func hasMarketplaceCommandPrefix(text string, command string) bool {
	if text == command {
		return true
	}
	if !strings.HasPrefix(text, command) {
		return false
	}
	suffix := strings.TrimPrefix(text, command)
	if suffix == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(suffix)
	return unicode.IsSpace(r)
}

func handleMarketplacePublicCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) {
	if hasMarketplaceCommandPrefix(text, "交易行详情") {
		handleMarketplaceDetail(bot, msg.Chat.ID, text)
		return
	}
	showMarketplaceListings(bot, msg.Chat.ID, text)
}

func handleMarketplacePrivateCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) {
	switch {
	case isMarketplaceListCommand(text):
		showMarketplaceListings(bot, msg.Chat.ID, text)
	case text == "交易行帮助":
		showMarketplaceHelp(bot, msg.Chat.ID, msg.From.ID)
	case text == "我的交易行":
		showMyMarketplaceListings(bot, msg.Chat.ID, msg.From.ID)
	case text == "我的购买" || text == "我的订单":
		showMyMarketplacePurchases(bot, msg.Chat.ID, msg.From.ID)
	case text == "上架商品":
		startMarketplaceListingWizard(bot, msg, session)
	case hasMarketplaceCommandPrefix(text, "交易行订单"):
		handleMarketplaceListingOrders(bot, msg, text)
	case hasMarketplaceCommandPrefix(text, "查交易订单"):
		handleMarketplaceAdminOrderQuery(bot, msg, text)
	case hasMarketplaceCommandPrefix(text, "强制下架商品"):
		handleMarketplaceForceCloseStart(bot, msg, text, session)
	case hasMarketplaceCommandPrefix(text, "举报订单"):
		handleMarketplaceDispute(bot, msg, text)
	case hasMarketplaceCommandPrefix(text, "交易行详情"):
		handleMarketplaceDetail(bot, msg.Chat.ID, text)
	case hasMarketplaceCommandPrefix(text, "购买商品"):
		handleMarketplaceBuy(bot, msg, text)
	case hasMarketplaceCommandPrefix(text, "下架商品"):
		handleMarketplaceClose(bot, msg, text)
	}
}

func showMarketplaceHelp(bot *tgbotapi.BotAPI, chatID int64, userID int64) {
	sendPlainTextNoMarkdown(bot, chatID, marketplaceHelpText(storage.GetUserRole(userID)))
}

func marketplaceHelpText(role string) string {
	var b strings.Builder
	b.WriteString("🧾 交易行订单与争议帮助\n\n")
	b.WriteString("订单号在哪里看：\n")
	b.WriteString("- 购买成功提示会显示订单号。\n")
	b.WriteString("- 私聊发送“" + textfmt.Copyable("我的购买") + "”或点击“" + "资产交易 -> 我的购买" + "”，可查看最近购买记录和订单号。\n\n")
	b.WriteString("买家：\n")
	b.WriteString("- 我的购买：查看最近购买记录，已购卡密可自助取回。\n")
	b.WriteString("- 举报订单 订单ID [原因]：提交异常订单争议，例如“" + textfmt.Copyable("举报订单 12 卡密无法使用") + "”。\n\n")
	b.WriteString("卖家：\n")
	b.WriteString("- 我的交易行：查看自己上架的商品和商品ID。\n")
	b.WriteString("- 交易行订单 商品ID：查看某个商品最近成交订单，例如“" + textfmt.Copyable("交易行订单 8") + "”。")
	if role == "admin" || role == "super_admin" {
		b.WriteString("\n\n管理员：\n")
		b.WriteString("- 查交易订单 订单ID：只读查看订单和争议记录，例如“" + textfmt.Copyable("查交易订单 12") + "”。")
		if role == "super_admin" {
			b.WriteString("\n- 强制下架商品 商品ID：超级管理员强制下架在售商品，需要原因和二次确认，例如“" + textfmt.Copyable("强制下架商品 8") + "”。")
		}
	}
	return b.String()
}

func startMarketplaceListingWizard(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) {
	if session == nil {
		return
	}
	session.SetStep("WAITING_MARKET_TYPE")
	telegram.SendPlainText(bot, msg.Chat.ID, "🛒 交易行上架\n\n请选择上架方式：\n1. 自由上架：需达到斗师境界，自定义商品名和卡密，成交后自动发卡密。\n2. 从背包上架：锁定乾坤袋物品，成交后自动转入买家背包。\n\n请发送 `1` 或 `2`。\n发送“"+textfmt.Copyable("取消")+"”可退出。")
}

func parseMarketplaceSessionInt(session *telegram.SessionState, key string, minValue, maxValue int) (int, error) {
	raw := strings.TrimSpace(session.GetTemp(key))
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid marketplace session integer: key=%s value=%s err=%w", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw), err)
	}
	if value < minValue || value > maxValue {
		return 0, fmt.Errorf("marketplace session integer out of range: key=%s value=%d range=%d-%d", textfmt.FormatPlainValue(key), value, minValue, maxValue)
	}
	return value, nil
}

func handleMarketplaceStep(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	if text == "取消" {
		telegram.ClearSession(userID)
		telegram.SendUserMainMenu(bot, chatID, "已取消交易行操作。")
		return
	}

	switch session.GetStep() {
	case "WAITING_MARKET_BUY_CONFIRM":
		if text != "确认购买商品" {
			telegram.SendPlainText(bot, chatID, "请回复 `确认购买商品` 完成购买，或回复 `取消` 退出。")
			return
		}
		listingID64, err := strconv.ParseUint(session.GetTemp("market_buy_listing_id"), 10, 64)
		if err != nil || listingID64 == 0 {
			telegram.ClearSession(userID)
			telegram.SendPlainText(bot, chatID, "❌ 购买会话异常，请重新发起购买。")
			return
		}
		qty, err := parseMarketplaceSessionInt(session, "market_buy_quantity", 1, marketplaceMaxBuyQuantity)
		if err != nil {
			telegram.ClearSession(userID)
			log.Printf("⚠️ 交易行购买确认会话数量异常: buyer=%d listing=%d err=%s", userID, listingID64, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, chatID, "❌ 购买会话异常，请重新发起购买。")
			return
		}
		telegram.ClearSession(userID)
		executeMarketplaceBuy(bot, msg, uint(listingID64), qty)

	case "WAITING_MARKET_TYPE":
		switch text {
		case "1", "自由上架":
			allowed, realmName, err := canCreateMarketplaceSecretListing(userID)
			if err != nil {
				log.Printf("❌ 交易行自由上架境界校验失败: seller=%d err=%s", userID, textfmt.FormatPlainError(err))
				telegram.SendPlainText(bot, chatID, "❌ 暂时无法校验斗气境界，请稍后再试。")
				return
			}
			if !allowed {
				telegram.SendPlainText(bot, chatID, fmt.Sprintf("❌ 自由卡密上架需达到斗师境界后方可使用。\n\n当前境界：%s\n\n道友可先潜心修行并完成突破；从背包上架不受此限制。", realmName))
				return
			}
			session.SetTemp("market_type", marketplaceTypeSecret)
			session.SetStep("WAITING_MARKET_NAME")
			telegram.SendPlainText(bot, chatID, "自由上架：请发送商品名称，"+marketplaceSecretListingNameRequirementText+"。")
		case "2", "从背包上架", "背包上架":
			session.SetTemp("market_type", marketplaceTypeInventory)
			session.SetStep("WAITING_MARKET_INVENTORY_ITEM")
			sendMarketplaceInventoryChoices(bot, chatID, userID)
		default:
			telegram.SendPlainText(bot, chatID, "请选择上架方式：发送 `1` 自由上架，或发送 `2` 从背包上架。")
		}

	case "WAITING_MARKET_NAME":
		name := strings.TrimSpace(text)
		if !validMarketplaceSecretListingName(name) {
			telegram.SendPlainText(bot, chatID, "商品名称需为 "+marketplaceSecretListingNameRequirementText+"，请重新发送：")
			return
		}
		session.SetTemp("market_name", name)
		session.SetStep("WAITING_MARKET_SECRETS")
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("第二步：请逐行发送卡密，最多 %d 条。仅支持 Bot 生成且未使用的邀请码或续期卡，同批不能混放两种类型。单条最多 %d 个字，不能包含制表符或其他控制字符。\n\n系统识别后会显示参考原价和可填单价范围，再由你定价。卡密加密保存，列表只展示脱敏预览。", marketplaceMaxSecretsPerPost, marketplaceMaxSecretLen))

	case "WAITING_MARKET_INVENTORY_ITEM":
		itemName := strings.TrimSpace(text)
		if game.IsCultivationTreasureItemName(itemName) {
			telegram.SendPlainText(bot, chatID, "⛔ 至宝为突破高境的天地奇珍，可通过秘境信物兑换或世界 Boss 掉落获得，严禁上架交易行。请发送其他物品名。")
			return
		}
		if !validMarketplaceInventoryItemName(itemName) {
			telegram.SendPlainText(bot, chatID, "物品名称需为 "+marketplaceInventoryItemNameRequirementText+"，请重新发送：")
			return
		}
		var inv model.Inventory
		if err := storage.DB.Where("user_id = ? AND item_name = ? AND quantity > 0", userID, itemName).First(&inv).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				telegram.SendPlainText(bot, chatID, "乾坤袋中没有该物品或数量不足，请重新发送物品名。")
			} else {
				log.Printf("⚠️ 交易行背包上架物品读取失败: seller=%d item=%s err=%s", userID, textfmt.FormatPlainValue(itemName), textfmt.FormatPlainError(err))
				telegram.SendPlainText(bot, chatID, "❌ 乾坤袋读取失败，请稍后重试。")
			}
			return
		}
		session.SetTemp("market_item_name", inv.ItemName)
		session.SetStep("WAITING_MARKET_INVENTORY_QUANTITY")
		telegram.SendPlainText(bot, chatID, marketplaceInventoryQuantityPrompt(inv.ItemName, inv.Quantity))

	case "WAITING_MARKET_INVENTORY_QUANTITY":
		qty, err := strconv.Atoi(text)
		if err != nil || qty < 1 || qty > marketplaceMaxInventoryUnits {
			telegram.SendPlainText(bot, chatID, fmt.Sprintf("数量需为 1-%d 的整数，请重新发送：", marketplaceMaxInventoryUnits))
			return
		}
		itemName := session.GetTemp("market_item_name")
		var inv model.Inventory
		if err := storage.DB.Where("user_id = ? AND item_name = ? AND quantity >= ?", userID, itemName, qty).First(&inv).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				telegram.SendPlainText(bot, chatID, "乾坤袋库存不足，请重新发送较小数量。")
			} else {
				log.Printf("⚠️ 交易行背包上架数量库存读取失败: seller=%d item=%s qty=%d err=%s", userID, textfmt.FormatPlainValue(itemName), qty, textfmt.FormatPlainError(err))
				telegram.SendPlainText(bot, chatID, "❌ 乾坤袋库存读取失败，请稍后重试。")
			}
			return
		}
		session.SetTemp("market_inventory_quantity", strconv.Itoa(qty))
		session.SetTemp("market_name", itemName)
		session.SetStep("WAITING_MARKET_PRICE")
		originalValue, _ := marketplaceInventoryOriginalValue(itemName)
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("将从乾坤袋锁定【%s】x%d。\n\n%s", marketplaceVisibleItemName(itemName), qty, marketplacePricingForValue(originalValue).prompt()))

	case "WAITING_MARKET_PRICE":
		price, err := strconv.Atoi(text)
		if err != nil || price < 1 || price > marketplaceMaxPrice {
			telegram.SendPlainText(bot, chatID, "价格需为 1-100000 的整数，请重新发送：")
			return
		}
		if session.GetTemp("market_type") == marketplaceTypeInventory {
			itemName := session.GetTemp("market_item_name")
			qty, err := parseMarketplaceSessionInt(session, "market_inventory_quantity", 1, marketplaceMaxInventoryUnits)
			if err != nil {
				telegram.ClearSession(userID)
				log.Printf("⚠️ 交易行背包上架会话数量异常: seller=%d item=%s err=%s", userID, textfmt.FormatPlainValue(itemName), textfmt.FormatPlainError(err))
				telegram.SendPlainText(bot, chatID, "❌ 上架会话异常，请重新发起交易行操作。")
				return
			}
			listingID, err := createMarketplaceInventoryListing(userID, textfmt.GetTelegramDisplayName(msg.From), itemName, price, qty)
			if err != nil {
				log.Printf("❌ 交易行背包上架失败: seller=%d item=%s qty=%d err=%s", userID, textfmt.FormatPlainValue(itemName), qty, textfmt.FormatPlainError(err))
				telegram.SendPlainText(bot, chatID, marketplaceCreateErrorText(err))
				return
			}
			telegram.ClearSession(userID)
			telegram.SendPlainText(bot, chatID, fmt.Sprintf(
				"✅ 已从乾坤袋上架交易行商品 #%d\n\n商品：%s\n单价：%d 积分\n库存：%d\n\n买家可私聊发送："+textfmt.Copyable("购买商品 %d"),
				listingID,
				marketplaceVisibleItemName(itemName),
				price,
				qty,
				listingID,
			))
			notifyMarketplaceListingCreated(bot, listingID, qty)
			return
		}
		handleMarketplaceSecretPrice(bot, msg, session, price)

	case "WAITING_MARKET_SECRETS":
		secrets, ok := parseMarketplaceSecrets(text)
		if !ok {
			telegram.SendPlainText(bot, chatID, "存在超过 200 个字，或包含制表符/控制字符的卡密，请删减后重新逐行发送。")
			return
		}
		if len(secrets) == 0 {
			telegram.SendPlainText(bot, chatID, "未识别到有效卡密，请逐行发送，单条最多 200 个字，且不能包含制表符或控制字符。")
			return
		}
		if len(secrets) > marketplaceMaxSecretsPerPost {
			telegram.SendPlainText(bot, chatID, fmt.Sprintf("单次最多上架 %d 条卡密，请减少后重新发送。", marketplaceMaxSecretsPerPost))
			return
		}

		pricing, err := inspectMarketplaceSecretPricing(userID, secrets)
		if err != nil {
			telegram.SendPlainText(bot, chatID, marketplaceCreateErrorText(err))
			return
		}
		// Keep the pending batch encrypted while the seller chooses a price.
		encrypted, err := encryptMarketplaceSecret(strings.Join(secrets, "\n"))
		if err != nil {
			telegram.SendPlainText(bot, chatID, marketplaceCreateErrorText(err))
			return
		}
		session.SetTemp("market_secrets_enc", encrypted)
		session.SetStep("WAITING_MARKET_PRICE")
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("已识别 %d 条系统卡密，以下为每条卡密的单价。\n\n%s", len(secrets), pricing.prompt()))
	case "WAITING_MARKET_FORCE_CLOSE_REASON":
		handleMarketplaceForceCloseReason(bot, msg, text, session)
	case "WAITING_MARKET_FORCE_CLOSE_CONFIRM":
		handleMarketplaceForceCloseConfirm(bot, msg, text, session)
	}
}

func handleMarketplaceSecretPrice(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState, price int) {
	userID, chatID := msg.From.ID, msg.Chat.ID
	raw, err := decryptMarketplaceSecret(session.GetTemp("market_secrets_enc"))
	if err != nil {
		telegram.ClearSession(userID)
		telegram.SendPlainText(bot, chatID, "❌ 上架会话异常，请重新发起交易行操作。")
		return
	}
	secrets, ok := parseMarketplaceSecrets(raw)
	if !ok || len(secrets) == 0 || len(secrets) > marketplaceMaxSecretsPerPost {
		telegram.ClearSession(userID)
		telegram.SendPlainText(bot, chatID, "❌ 上架会话异常，请重新发起交易行操作。")
		return
	}
	name := session.GetTemp("market_name")
	listingID, err := createMarketplaceSecretListing(userID, textfmt.GetTelegramDisplayName(msg.From), name, price, secrets)
	if err != nil {
		log.Printf("❌ 交易行上架失败: seller=%d err=%s", userID, textfmt.FormatPlainError(err))
		message := marketplaceCreateErrorText(err)
		if errors.Is(err, storage.ErrMarketplaceVerifiedInvalid) || errors.Is(err, storage.ErrMarketplaceSecretOwnerMismatch) || errors.Is(err, storage.ErrMarketplaceDuplicateSecret) || errors.Is(err, errMarketplaceNoCommonPrice) {
			session.SetTemp("market_secrets_enc", "")
			session.SetStep("WAITING_MARKET_SECRETS")
			message += "\n\n请重新逐行发送卡密，或发送“取消”退出。"
		}
		telegram.SendPlainText(bot, chatID, message)
		return
	}
	telegram.ClearSession(userID)
	telegram.SendPlainText(bot, chatID, fmt.Sprintf(
		"✅ 已上架交易行商品 #%d\n\n商品：%s\n单价：%d 积分\n库存：%d\n\n买家可私聊发送："+textfmt.Copyable("购买商品 %d"),
		listingID, marketplaceVisibleItemName(name), price, len(secrets), listingID,
	))
	notifyMarketplaceListingCreated(bot, listingID, len(secrets))
}

func parseMarketplaceSecrets(text string) ([]string, bool) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	seen := make(map[string]bool)
	for _, line := range lines {
		code := strings.TrimSpace(line)
		if code == "" {
			continue
		}
		if !validMarketplaceSecretCode(code) {
			return nil, false
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	return out, true
}
