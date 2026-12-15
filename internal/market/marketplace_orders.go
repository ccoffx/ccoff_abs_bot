package market

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func showMyMarketplacePurchases(bot *tgbotapi.BotAPI, chatID int64, buyerID int64) {
	var purchases []model.MarketplacePurchase
	if err := storage.DB.Where("buyer_id = ?", buyerID).
		Order("created_at DESC").
		Limit(10).
		Find(&purchases).Error; err != nil {
		log.Printf("⚠️ 我的交易行购买记录读取失败: buyer=%d err=%s", buyerID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "❌ 查询购买记录失败，请稍后再试。")
		return
	}
	if len(purchases) == 0 {
		telegram.SendPlainText(bot, chatID, "你还没有交易行购买记录。")
		return
	}

	var b strings.Builder
	b.WriteString("📦 我的交易行购买\n\n")
	for _, purchase := range purchases {
		itemName := marketplaceDisplayText(purchase.ItemName, marketplaceDisplayNameMaxLen, "-")
		gross := MarketplacePurchaseGrossAmount(purchase)
		deliveryType, err := marketplacePurchaseDeliveryType(purchase.DeliveryType)
		if err != nil {
			b.WriteString(fmt.Sprintf(
				"订单 #%d｜%s｜%d 积分\n交付：类型异常，请联系管理员核查订单。\n\n",
				purchase.ID,
				itemName,
				gross,
			))
			continue
		}
		if deliveryType == spiritfire.ListingType {
			b.WriteString(fmt.Sprintf("订单 #%d｜%s｜%d 积分\n交付：唯一异火归属已转移，可在我的异火查看。\n\n", purchase.ID, itemName, gross))
			continue
		}
		if deliveryType == marketplaceTypeInventory {
			b.WriteString(fmt.Sprintf(
				"订单 #%d｜%s x%d｜%d 积分\n交付：已放入乾坤袋\n\n",
				purchase.ID,
				itemName,
				purchase.Quantity,
				gross,
			))
			continue
		}

		var secret model.MarketplaceSecret
		codeText := "卡密读取失败，请联系管理员核查订单。"
		if err := marketplacePurchaseSecretQuery(storage.DB, purchase, buyerID).First(&secret).Error; err == nil {
			if code, err := decryptMarketplaceSecret(secret.CodeEnc); err == nil {
				codeText = textfmt.Copyable(code)
			} else {
				log.Printf("⚠️ 交易行我的购买卡密解密失败: order=%d listing=%d secret=%d buyer=%d err=%s", purchase.ID, purchase.ListingID, purchase.SecretID, buyerID, textfmt.FormatPlainError(err))
			}
		} else {
			log.Printf("⚠️ 交易行我的购买卡密读取失败: order=%d listing=%d secret=%d buyer=%d err=%s", purchase.ID, purchase.ListingID, purchase.SecretID, buyerID, textfmt.FormatPlainError(err))
		}
		b.WriteString(fmt.Sprintf(
			"订单 #%d｜%s｜%d 积分\n卡密：%s\n\n",
			purchase.ID,
			itemName,
			gross,
			codeText,
		))
	}
	sendPlainTextNoMarkdown(bot, chatID, strings.TrimSpace(b.String()))
}

func marketplacePurchaseSecretQuery(db *gorm.DB, purchase model.MarketplacePurchase, buyerID int64) *gorm.DB {
	where, args := marketplacePurchaseSecretWhere(purchase, buyerID)
	return db.Where(where, args...)
}

func marketplacePurchaseDeliveryType(deliveryType string) (string, error) {
	return MarketplaceListingTypeForPurchase(deliveryType)
}

func marketplacePurchaseSecretWhere(purchase model.MarketplacePurchase, buyerID int64) (string, []interface{}) {
	return "id = ? AND listing_id = ? AND buyer_id = ? AND status = ?", []interface{}{
		purchase.SecretID,
		purchase.ListingID,
		buyerID,
		marketplaceSecretSold,
	}
}

func handleMarketplaceListingOrders(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) {
	listingID, ok := parseMarketplaceID(text, "交易行订单")
	if !ok {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("交易行订单 商品ID"))
		return
	}

	var listing model.MarketplaceListing
	if err := storage.DB.Where("id = ? AND seller_id = ?", listingID, msg.From.ID).First(&listing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 未找到本人交易行商品。")
		} else {
			log.Printf("⚠️ 交易行商品订单读取商品失败: seller=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品订单状态读取失败，请稍后重试。")
		}
		return
	}

	var purchases []model.MarketplacePurchase
	if err := storage.DB.Where("listing_id = ?", listingID).Order("created_at DESC").Limit(20).Find(&purchases).Error; err != nil {
		log.Printf("⚠️ 交易行商品订单列表读取失败: seller=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 查询交易行订单失败，请稍后再试。")
		return
	}
	if len(purchases) == 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, "该商品暂无成交订单。")
		return
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("🧾 交易行订单 · #%d %s\n\n", listing.ID, marketplaceVisibleItemName(listing.Name)))
	buyerNames := storage.LoadGroupNames(storage.DB, purchases, func(purchase model.MarketplacePurchase) int64 { return purchase.BuyerID })
	sellerName := displayMarketplaceSeller(listing)
	for _, purchase := range purchases {
		b.WriteString(formatMarketplacePurchaseLine(purchase, buyerNames.Or(purchase.BuyerID, ""), sellerName, false))
	}
	sendPlainTextNoMarkdown(bot, msg.Chat.ID, strings.TrimSpace(b.String()))
}

func handleMarketplaceAdminOrderQuery(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) {
	if storage.GetUserRole(msg.From.ID) != "super_admin" && storage.GetUserRole(msg.From.ID) != "admin" {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 权限不足。")
		return
	}

	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "查交易订单"))
	orderID, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || orderID == 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("查交易订单 订单ID"))
		return
	}

	var purchase model.MarketplacePurchase
	if err := storage.DB.First(&purchase, uint(orderID)).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 未找到该交易订单。")
		} else {
			log.Printf("⚠️ 管理员查询交易订单读取失败: admin=%d order=%d err=%s", msg.From.ID, orderID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 交易订单读取失败，请稍后重试。")
		}
		return
	}

	var disputes []model.MarketplaceDispute
	disputeErr := storage.DB.Where("purchase_id = ?", purchase.ID).Order("created_at DESC").Limit(5).Find(&disputes).Error
	if disputeErr != nil {
		log.Printf("⚠️ 交易订单争议记录读取失败: purchase=%d admin=%d err=%s", purchase.ID, msg.From.ID, textfmt.FormatPlainError(disputeErr))
	}

	var b strings.Builder
	b.WriteString("🧾 交易订单详情\n\n")
	buyerName := storage.GroupNameIn(storage.DB, purchase.BuyerID, "")
	sellerName := storage.GroupNameIn(storage.DB, purchase.SellerID, "")
	b.WriteString(formatMarketplacePurchaseLine(purchase, buyerName, sellerName, true))
	if disputeErr != nil {
		b.WriteString("\n争议记录：读取失败，请稍后重试。\n")
	} else if len(disputes) > 0 {
		b.WriteString("\n争议记录：\n")
		for _, dispute := range disputes {
			b.WriteString(fmt.Sprintf("- #%d｜%s｜%s\n",
				dispute.ID,
				marketplaceDisputeStatusText(dispute.Status),
				marketplaceDisplayText(dispute.Reason, marketplaceDisplayPreviewMaxLen, "-"),
			))
		}
	}
	sendPlainTextNoMarkdown(bot, msg.Chat.ID, strings.TrimSpace(b.String()))
}

func handleMarketplaceForceCloseStart(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) {
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "强制下架商品请在私聊中执行。")
		return
	}
	if !storage.IsSuperAdmin(msg.From.ID) {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 权限不足：强制下架商品仅限超级管理员。")
		return
	}
	if session == nil {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 会话状态异常，请稍后重试。")
		return
	}
	listingID, ok := parseMarketplaceID(text, "强制下架商品")
	if !ok {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("强制下架商品 商品ID"))
		return
	}

	session.SetTemp("market_force_close_listing_id", strconv.FormatUint(uint64(listingID), 10))
	session.SetStep("WAITING_MARKET_FORCE_CLOSE_REASON")
	handleMarketplaceForceCloseReason(bot, msg, "", session)
}

func handleMarketplaceForceCloseReason(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) {
	if !storage.IsSuperAdmin(msg.From.ID) {
		telegram.ClearSession(msg.From.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 权限不足：强制下架商品仅限超级管理员。")
		return
	}
	reason := storage.AutomaticAdminReason
	listingID, err := strconv.ParseUint(session.GetTemp("market_force_close_listing_id"), 10, 64)
	if err != nil || listingID == 0 {
		telegram.ClearSession(msg.From.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 会话状态异常，请重新发起强制下架。")
		return
	}

	listing, stock, err := loadMarketplaceActiveListingForAdmin(uint(listingID))
	if err != nil {
		telegram.ClearSession(msg.From.ID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 该商品已不在售，无需强制下架。")
		} else {
			log.Printf("⚠️ 强制下架确认前商品读取失败: admin=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品状态读取失败，请稍后重试。")
		}
		return
	}

	session.SetTemp("market_force_close_reason", reason)
	session.SetStep("WAITING_MARKET_FORCE_CLOSE_CONFIRM")
	sendPlainTextNoMarkdown(bot, msg.Chat.ID, fmt.Sprintf(
		"⚠️ 强制下架二次确认\n\n%s\n原因：%s\n\n确认执行请回复："+textfmt.Copyable("确认强制下架")+"\n取消请回复："+textfmt.Copyable("取消"),
		marketplaceForceCloseListingSummary(listing, stock),
		textfmt.FormatPlainValue(reason),
	))
}

func handleMarketplaceForceCloseConfirm(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) {
	if !storage.IsSuperAdmin(msg.From.ID) {
		telegram.ClearSession(msg.From.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 权限不足：强制下架商品仅限超级管理员。")
		return
	}
	if text != "确认强制下架" {
		telegram.ClearSession(msg.From.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, "🛑 已取消强制下架。")
		return
	}
	listingID64, err := strconv.ParseUint(session.GetTemp("market_force_close_listing_id"), 10, 64)
	if err != nil || listingID64 == 0 {
		telegram.ClearSession(msg.From.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 会话状态异常，请重新发起强制下架。")
		return
	}
	reason, ok := storage.ValidateAdminReason(session.GetTemp("market_force_close_reason"))
	if !ok {
		telegram.ClearSession(msg.From.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 操作原因异常，请重新发起强制下架。")
		return
	}

	result, err := forceCloseMarketplaceListingInTx(storage.DB, msg.From.ID, uint(listingID64), reason)
	telegram.ClearSession(msg.From.ID)
	if err != nil {
		if errors.Is(err, storage.ErrMarketplaceCloseNotFound) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 该商品已不在售，无需强制下架。")
			return
		}
		if errors.Is(err, storage.ErrMarketplaceSellerMismatch) {
			handleMarketplaceSellerMismatch(bot, uint(listingID64), "force_close")
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品卖家数据异常，已暂停交易并通知管理员核查。")
			return
		}
		if errors.Is(err, storage.ErrMarketplaceInvalidType) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品类型异常，强制下架已中止，请人工核查。")
			return
		}
		log.Printf("⚠️ 强制下架交易行商品失败: admin=%d listing=%d err=%s", msg.From.ID, listingID64, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 强制下架失败，请稍后重试。")
		return
	}

	sendPlainTextNoMarkdown(bot, msg.Chat.ID, fmt.Sprintf(
		"✅ 已强制下架交易行商品 #%d\n\n商品：%s\n卖家：%s\n卖家 TG ID：%d\n退回未售背包数量：%d",
		result.Listing.ID,
		marketplaceVisibleItemName(result.Listing.Name),
		textfmt.TelegramNameMention(result.Listing.SellerID, displayMarketplaceSeller(result.Listing), marketplaceDisplayNameMaxLen),
		result.Listing.SellerID,
		result.RefundQuantity,
	))
	notifyMarketplaceForceClosedSeller(bot, result, reason, msg.From.ID)
}

func loadMarketplaceActiveListingForAdmin(listingID uint) (model.MarketplaceListing, int64, error) {
	var listing model.MarketplaceListing
	if err := marketplaceActiveListingQuery(storage.DB, time.Now()).Where("id = ?", listingID).First(&listing).Error; err != nil {
		return model.MarketplaceListing{}, 0, err
	}
	stock, err := countMarketplaceListingStock(listingID)
	if err != nil {
		return model.MarketplaceListing{}, 0, err
	}
	return listing, stock, nil
}

func marketplaceForceCloseListingSummary(listing model.MarketplaceListing, stock int64) string {
	return fmt.Sprintf(
		"商品：#%d %s\n类型：%s\n单价：%d 积分\n库存：%d\n卖家：%s\n卖家 TG ID：%d",
		listing.ID,
		marketplaceVisibleItemName(listing.Name),
		marketplaceTypeText(listing.ListingType),
		listing.Price,
		stock,
		textfmt.TelegramNameMention(listing.SellerID, displayMarketplaceSeller(listing), marketplaceDisplayNameMaxLen),
		listing.SellerID,
	)
}

func handleMarketplaceDispute(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) {
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "举报订单"))
	parts := strings.Fields(raw)
	if len(parts) < 1 {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("举报订单 订单ID [原因]"))
		return
	}
	orderID, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil || orderID == 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("举报订单 订单ID [原因]"))
		return
	}
	reason := strings.TrimSpace(strings.TrimPrefix(raw, parts[0]))
	if reason == "" {
		reason = "用户提交订单异常举报"
	}
	if !validMarketplaceDisputeReason(reason) {
		telegram.SendPlainText(bot, msg.Chat.ID, "举报原因需为 3-200 个字，且不能包含换行、制表符或控制字符。")
		return
	}

	var purchase model.MarketplacePurchase
	if err := storage.DB.Where("id = ? AND buyer_id = ?", uint(orderID), msg.From.ID).First(&purchase).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 未找到你的该笔交易订单。")
		} else {
			log.Printf("⚠️ 交易争议订单读取失败: buyer=%d order=%d err=%s", msg.From.ID, orderID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 交易订单读取失败，请稍后重试。")
		}
		return
	}
	hasOpenDispute, err := hasOpenMarketplaceDispute(storage.DB, purchase.ID, msg.From.ID)
	if err != nil {
		log.Printf("⚠️ 查询交易争议失败: purchase=%d buyer=%d err=%s", purchase.ID, msg.From.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 举报状态查询失败，请稍后再试。")
		return
	}
	if hasOpenDispute {
		telegram.SendPlainText(bot, msg.Chat.ID, "该订单已有处理中争议，请等待管理员处理。")
		return
	}

	dispute := model.MarketplaceDispute{
		PurchaseID: purchase.ID,
		ListingID:  purchase.ListingID,
		SellerID:   purchase.SellerID,
		BuyerID:    purchase.BuyerID,
		Reason:     reason,
		Status:     marketplaceDisputeOpen,
	}
	if err := createMarketplaceDisputeInTx(storage.DB, &dispute); err != nil {
		if storage.IsUniqueConstraintError(err) {
			telegram.SendPlainText(bot, msg.Chat.ID, "该订单已有处理中争议，请等待管理员处理。")
			return
		}
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 举报提交失败，请稍后再试。")
		return
	}
	telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 已提交交易争议 #%d，管理员可用 `查交易订单 %d` 查看。", dispute.ID, purchase.ID))
}

func hasOpenMarketplaceDispute(db *gorm.DB, purchaseID uint, buyerID int64) (bool, error) {
	if db == nil || purchaseID == 0 || buyerID == 0 {
		return false, nil
	}
	var count int64
	if err := db.Model(&model.MarketplaceDispute{}).
		Where("purchase_id = ? AND buyer_id = ? AND status = ?", purchaseID, buyerID, marketplaceDisputeOpen).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func validMarketplaceDisputeReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	reasonLen := len([]rune(reason))
	if reasonLen < marketplaceMinDisputeReasonLen || reasonLen > marketplaceMaxDisputeReasonLen {
		return false
	}
	return !textfmt.ContainsDisallowedControl(reason, false)
}
