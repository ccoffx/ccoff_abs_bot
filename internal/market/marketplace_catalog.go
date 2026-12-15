package market

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func showMarketplaceListings(bot *tgbotapi.BotAPI, chatID int64, text string) {
	filter := parseMarketplaceListFilter(text)
	if !filter.Valid {
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("交易行筛选关键词需为 1-%d 个字，且不能包含换行、制表符或控制/分隔字符。", marketplaceMaxFilterLen))
		return
	}
	var listings []model.MarketplaceListing
	query := marketplaceActiveListingQuery(storage.DB, time.Now()).
		Where(marketplaceListingHasStockCondition(), marketplaceSecretAvailable).
		Where(marketplaceListingAllowedTypeCondition(), marketplaceTypeSecret, marketplaceTypeInventory)
	switch filter.Kind {
	case marketplaceTypeSecret:
		query = query.Where("listing_type = ?", marketplaceTypeSecret)
	case spiritfire.ListingType:
		query = query.Where("listing_type = ?", spiritfire.ListingType)
	case marketplaceTypeInventory:
		query = query.Where("listing_type = ?", marketplaceTypeInventory)
	}
	if filter.Keyword != "" {
		like := marketplaceLikePattern(filter.Keyword)
		query = query.Where("(name LIKE ? ESCAPE '\\' OR item_name LIKE ? ESCAPE '\\')", like, like)
	}

	if err := query.Order("updated_at DESC").Limit(10).Find(&listings).Error; err != nil {
		log.Printf("⚠️ 交易行列表读取失败: chat=%d kind=%s keyword=%s err=%s", chatID, textfmt.FormatPlainValue(filter.Kind), textfmt.FormatPlainValue(filter.Keyword), textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "❌ 查询交易行失败，请稍后再试。")
		return
	}

	if len(listings) == 0 {
		telegram.SendPlainText(bot, chatID, "🛒 交易行暂时没有在售商品。\n\n私聊发送“"+textfmt.Copyable("上架商品")+"”可以寄售卡密。")
		return
	}

	var b strings.Builder
	title := marketplaceListTitle(filter)
	b.WriteString(title + "\n\n")
	names := storage.LoadGroupNames(storage.DB, listings, func(listing model.MarketplaceListing) int64 { return listing.SellerID })
	for _, listing := range listings {
		sellerName := textfmt.TelegramNameMention(listing.SellerID, names.Or(listing.SellerID, listing.SellerName), marketplaceDisplayNameMaxLen)
		stock, stockErr := countMarketplaceListingStock(listing.ID)
		if stockErr != nil {
			log.Printf("⚠️ 查询交易行库存失败: listing=%d err=%s", listing.ID, textfmt.FormatPlainError(stockErr))
			b.WriteString(fmt.Sprintf(
				"#%d 【%s】\n类型：%s｜价格：%d 积分｜库存：读取失败｜卖家：%s\n%s%s剩余：%s\n\n",
				listing.ID,
				marketplaceMarkdownItemName(listing.Name),
				marketplaceTypeText(listing.ListingType),
				listing.Price,
				sellerName,
				marketplaceListingPillEffectLine(listing.ListingType, listing.Name),
				marketplaceSecretVerificationLine(listing.ListingType, listing.SecretSource),
				textfmt.EscapeMarkdown(marketplaceListingRemainingText(listing, time.Now())),
			))
			continue
		}
		if stock <= 0 {
			continue
		}
		b.WriteString(fmt.Sprintf(
			"#%d 【%s】\n类型：%s｜价格：%d 积分｜库存：%d｜卖家：%s\n%s%s剩余：%s\n发送："+textfmt.Copyable("购买商品 %d")+"\n\n",
			listing.ID,
			marketplaceMarkdownItemName(listing.Name),
			marketplaceTypeText(listing.ListingType),
			listing.Price,
			stock,
			sellerName,
			marketplaceListingPillEffectLine(listing.ListingType, listing.Name),
			marketplaceSecretVerificationLine(listing.ListingType, listing.SecretSource),
			textfmt.EscapeMarkdown(marketplaceListingRemainingText(listing, time.Now())),
			listing.ID,
		))
	}

	outText := strings.TrimSpace(b.String())
	if outText == title {
		outText = "🛒 交易行暂时没有有库存的在售商品。"
	}
	telegram.ReplyText(bot, chatID, outText)
}

func notifyMarketplaceListingCreated(bot *tgbotapi.BotAPI, listingID uint, stock int) {
	if bot == nil || config.AppConfig == nil || config.AppConfig.NoticeGroupID == 0 || listingID == 0 {
		return
	}

	var listing model.MarketplaceListing
	if err := storage.DB.First(&listing, listingID).Error; err != nil {
		log.Printf("⚠️ 交易行上架群提醒读取商品失败: listing=%d err=%s", listingID, textfmt.FormatPlainError(err))
		return
	}
	text := formatMarketplaceListingGroupNotice(listing, stock)
	msg := tgbotapi.NewMessage(config.AppConfig.NoticeGroupID, text)
	msg.ParseMode = "Markdown"
	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("交易行上架群提醒发送失败: listing=%d chat=%d err=%s", listingID, config.AppConfig.NoticeGroupID, textfmt.FormatTelegramSendError(err))
	}
}

func formatMarketplaceListingGroupNotice(listing model.MarketplaceListing, stock int) string {
	seller := textfmt.TelegramNameMention(listing.SellerID, displayMarketplaceSeller(listing), marketplaceDisplayNameMaxLen)
	return fmt.Sprintf(
		"🛒 **【交易行新货上架】**\n\n"+
			"商品：%s\n"+
			"%s"+
			"%s"+
			"类型：%s\n"+
			"单价：`%d` 积分\n"+
			"库存：`%d`\n"+
			"有效期：`48小时`\n"+
			"卖家：%s\n\n"+
			"查看：`交易行详情 %d`\n"+
			"购买：私聊 Bot 发送 `购买商品 %d`",
		marketplaceMarkdownItemName(listing.Name),
		marketplaceListingPillEffectLine(listing.ListingType, listing.Name),
		marketplaceSecretVerificationLine(listing.ListingType, listing.SecretSource),
		textfmt.EscapeMarkdown(marketplaceTypeText(listing.ListingType)),
		max(listing.Price, 0),
		max(stock, 0),
		seller,
		listing.ID,
		listing.ID,
	)
}

func marketplaceListingHasStockCondition() string {
	return "EXISTS (SELECT 1 FROM marketplace_secrets ms WHERE ms.listing_id = marketplace_listings.id AND ms.status = ? AND ms.deleted_at IS NULL)"
}

func marketplaceListingAllowedTypeCondition() string {
	return "(listing_type = ? OR listing_type = ? OR listing_type = 'spirit_fire')"
}

type marketplaceListFilter struct {
	Kind    string
	Keyword string
	Label   string
	Valid   bool
}

func marketplaceListTitle(filter marketplaceListFilter) string {
	title := "🛒 交易行在售商品"
	if filter.Label != "" {
		title += " · " + textfmt.EscapeMarkdown(filter.Label)
	}
	return title
}

func marketplaceLikePattern(keyword string) string {
	return "%" + escapeMarketplaceLikeKeyword(keyword) + "%"
}

func escapeMarketplaceLikeKeyword(keyword string) string {
	var b strings.Builder
	for _, r := range keyword {
		switch r {
		case '\\', '%', '_':
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func parseMarketplaceListFilter(text string) marketplaceListFilter {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, "交易行列表")
	text = strings.TrimPrefix(text, "交易行")
	raw := strings.TrimSpace(text)
	if raw == "" {
		return marketplaceListFilter{Valid: true}
	}

	switch raw {
	case "卡密", "自由", "自由卡密":
		return marketplaceListFilter{Kind: marketplaceTypeSecret, Label: "自由卡密", Valid: true}
	case "背包", "背包物品":
		return marketplaceListFilter{Kind: marketplaceTypeInventory, Label: "背包物品", Valid: true}
	case "异火":
		return marketplaceListFilter{Kind: spiritfire.ListingType, Label: "异火", Valid: true}
	case "丹药", "灵草", "种子":
		return marketplaceListFilter{Kind: marketplaceTypeInventory, Keyword: raw, Label: raw, Valid: true}
	default:
		if !validMarketplaceFilterKeyword(raw) {
			return marketplaceListFilter{}
		}
		return marketplaceListFilter{Keyword: raw, Label: raw, Valid: true}
	}
}

func validMarketplaceFilterKeyword(keyword string) bool {
	keyword = strings.TrimSpace(keyword)
	keywordLen := len([]rune(keyword))
	if keywordLen == 0 || keywordLen > marketplaceMaxFilterLen {
		return false
	}
	if textfmt.ContainsDisallowedControl(keyword, false) {
		return false
	}
	return true
}

func showMyMarketplaceListings(bot *tgbotapi.BotAPI, chatID int64, sellerID int64) {
	var listings []model.MarketplaceListing
	if err := storage.DB.Where("seller_id = ?", sellerID).
		Order("updated_at DESC").
		Limit(20).
		Find(&listings).Error; err != nil {
		log.Printf("⚠️ 我的交易行列表读取失败: seller=%d err=%s", sellerID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "❌ 查询我的交易行失败，请稍后再试。")
		return
	}
	if len(listings) == 0 {
		telegram.SendPlainText(bot, chatID, "你还没有上架过商品。")
		return
	}

	var b strings.Builder
	b.WriteString("🧾 我的交易行\n\n")
	now := time.Now()
	for _, listing := range listings {
		stock, stockErr := countMarketplaceListingStock(listing.ID)
		if stockErr != nil {
			log.Printf("⚠️ 查询我的交易行库存失败: seller=%d listing=%d err=%s", sellerID, listing.ID, textfmt.FormatPlainError(stockErr))
		}
		b.WriteString(fmt.Sprintf(
			"#%d 【%s】｜%s｜%s\n价格：%d｜库存：%s｜已售：%d\n有效期：%s\n",
			listing.ID,
			marketplaceMarkdownItemName(listing.Name),
			marketplaceTypeText(listing.ListingType),
			marketplaceEffectiveStatusText(listing, now),
			listing.Price,
			marketplaceStockText(stock, stockErr == nil),
			listing.SoldCount,
			textfmt.EscapeMarkdown(marketplaceListingRemainingText(listing, now)),
		))
		if listing.Status == marketplaceStatusActive {
			b.WriteString(fmt.Sprintf("下架：下架商品 %d\n", listing.ID))
		}
		b.WriteString("\n")
	}
	telegram.ReplyText(bot, chatID, strings.TrimSpace(b.String()))
}

func handleMarketplaceDetail(bot *tgbotapi.BotAPI, chatID int64, text string) {
	id, ok := parseMarketplaceID(text, "交易行详情")
	if !ok {
		telegram.SendPlainText(bot, chatID, "用法："+textfmt.Copyable("交易行详情 商品ID"))
		return
	}

	var listing model.MarketplaceListing
	if err := storage.DB.First(&listing, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.SendPlainText(bot, chatID, "❌ 未找到该交易行商品。")
		} else {
			log.Printf("⚠️ 交易行详情商品读取失败: listing=%d chat=%d err=%s", id, chatID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, chatID, "❌ 商品状态读取失败，请稍后重试。")
		}
		return
	}
	stock, stockErr := countMarketplaceListingStock(listing.ID)
	stockText := marketplaceStockText(stock, stockErr == nil)
	if stockErr != nil {
		log.Printf("⚠️ 查询交易行详情库存失败: listing=%d err=%s", listing.ID, textfmt.FormatPlainError(stockErr))
	}
	now := time.Now()
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"🛒 交易行商品 #%d\n\n商品：%s\n%s%s类型：%s\n价格：%d 积分\n状态：%s\n库存：%s\n已售：%d\n有效期：%s\n卖家：%s\n\n%s",
		listing.ID,
		marketplaceMarkdownItemName(listing.Name),
		marketplaceListingPillEffectLine(listing.ListingType, listing.Name),
		marketplaceSecretVerificationLine(listing.ListingType, listing.SecretSource),
		marketplaceTypeText(listing.ListingType),
		listing.Price,
		marketplaceEffectiveStatusText(listing, now),
		stockText,
		listing.SoldCount,
		textfmt.EscapeMarkdown(marketplaceListingRemainingText(listing, now)),
		textfmt.TelegramNameMention(listing.SellerID, displayMarketplaceSeller(listing), marketplaceDisplayNameMaxLen),
		marketplaceDetailActionTextWithStockStatus(listing, stock, stockErr == nil),
	))
}

func marketplacePillEffectLine(itemName string) string {
	if effect := game.PillEffectSummary(itemName); effect != "" {
		return "功效：" + textfmt.EscapeMarkdown(effect) + "\n"
	}
	return ""
}

func marketplaceListingPillEffectLine(listingType string, itemName string) string {
	if listingType != marketplaceTypeInventory {
		return ""
	}
	return marketplacePillEffectLine(itemName)
}

func marketplaceDetailActionTextWithStockStatus(listing model.MarketplaceListing, stock int64, stockAvailable bool) string {
	if _, err := MarketplaceListingTypeForPurchase(listing.ListingType); err != nil {
		return "该商品类型异常，暂不可购买，请联系管理员核查。"
	}
	if listing.Status == marketplaceStatusReview {
		return "该商品数据异常，已暂停交易并等待管理员核查。"
	}
	if listing.Status != marketplaceStatusActive {
		return "该商品已下架，无法购买。"
	}
	if MarketplaceListingExpired(listing, time.Now()) {
		return "该商品已到期，系统将自动下架，无法购买。"
	}
	if !stockAvailable {
		return "库存状态暂不可用，请稍后再试。"
	}
	if listing.Status == marketplaceStatusActive && stock > 0 {
		return fmt.Sprintf("购买请私聊发送："+textfmt.Copyable("购买商品 %d"), listing.ID)
	}
	if listing.Status == marketplaceStatusActive {
		return "该商品当前库存不足，暂不可购买。"
	}
	return "该商品暂不可购买。"
}
