package market

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleMarketplaceBuy(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) {
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "购买商品请私聊 Bot 执行。")
		return
	}

	listingID, buyQty, ok := parseMarketplaceBuyCommand(text)
	if !ok {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("购买商品 商品ID [数量]"))
		return
	}
	if buyQty > marketplaceMaxBuyQuantity {
		telegram.SendPlainText(bot, msg.Chat.ID, marketplaceBuyQuantityTooLargeText())
		return
	}

	if shouldConfirmMarketplaceBuy(listingID, buyQty) {
		var listing model.MarketplaceListing
		if err := marketplaceActiveListingQuery(storage.DB, time.Now()).Where("id = ?", listingID).First(&listing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品不存在或已下架。")
			} else {
				log.Printf("⚠️ 交易行购买确认商品读取失败: buyer=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(err))
				telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品状态读取失败，请稍后重试。")
			}
			return
		}
		stock, stockErr := countMarketplaceListingStock(listingID)
		if stockErr != nil {
			log.Printf("❌ 交易行购买确认库存查询失败: buyer=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(stockErr))
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品库存状态暂不可用，请稍后重试。")
			return
		}
		if int64(buyQty) > stock {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品库存不足。")
			return
		}
		confirmText, err := marketplaceBuyConfirmText(listing, buyQty, stock, msg.From.ID)
		if err != nil {
			if marketplaceBuyErrorShouldLog(err) {
				log.Printf("❌ 交易行购买确认失败: buyer=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(err))
			}
			telegram.SendPlainText(bot, msg.Chat.ID, marketplaceBuyErrorText(err))
			return
		}
		session := telegram.GetSession(msg.From.ID)
		session.SetTemp("market_buy_listing_id", fmt.Sprintf("%d", listingID))
		session.SetTemp("market_buy_quantity", fmt.Sprintf("%d", buyQty))
		session.SetStep("WAITING_MARKET_BUY_CONFIRM")
		telegram.SendPlainText(bot, msg.Chat.ID, confirmText)
		return
	}

	executeMarketplaceBuy(bot, msg, listingID, buyQty)
}

func executeMarketplaceBuy(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, listingID uint, buyQty int) {
	result, err := purchaseMarketplaceListing(msg.From.ID, listingID, buyQty, textfmt.GetTelegramDisplayName(msg.From))
	if err != nil {
		if errors.Is(err, storage.ErrMarketplaceSellerMismatch) {
			handleMarketplaceSellerMismatch(bot, listingID, "purchase")
		}
		if marketplaceBuyErrorShouldLog(err) {
			log.Printf("❌ 交易行购买失败: buyer=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(err))
		}
		telegram.SendPlainText(bot, msg.Chat.ID, marketplaceBuyErrorText(err))
		return
	}

	if result.Listing.ListingType == spiritfire.ListingType {
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("🔥 购买成功：【%s】已归你所有，扣除%d积分。订单：%s。发送“我的异火”，掌控后再选择启用。", result.Listing.Name, result.GrossAmount, result.PurchaseIDText()))
	} else if result.Listing.ListingType == marketplaceTypeInventory {
		telegram.SendPlainText(bot, msg.Chat.ID, marketplaceInventoryPurchaseSuccessText(result))
	} else {
		sendPlainTextNoMarkdown(bot, msg.Chat.ID, marketplaceSecretPurchaseSuccessText(result))
	}
	if result.Listing.SellerID != 0 {
		telegram.SendPlainText(bot, result.Listing.SellerID, marketplaceSellerDealNoticeText(result))
	}
}

func marketplaceBuyQuantityTooLargeText() string {
	return fmt.Sprintf("❌ 单次最多购买 %d 件。", marketplaceMaxBuyQuantity)
}

func marketplaceInventoryPurchaseSuccessText(result marketplacePurchaseResult) string {
	return fmt.Sprintf(
		"✅ 交易行购买成功\n\n商品：%s x%d\n%s扣除：%d 积分\n订单：%s\n\n物品已放入乾坤袋。",
		marketplaceVisibleItemName(result.Listing.Name),
		result.Quantity,
		marketplaceListingPillEffectLine(result.Listing.ListingType, result.Listing.Name),
		result.GrossAmount,
		result.PurchaseIDText(),
	)
}

func marketplaceSecretPurchaseSuccessText(result marketplacePurchaseResult) string {
	return fmt.Sprintf(
		"✅ 交易行购买成功\n\n商品：%s x%d\n%s%s扣除：%d 积分\n订单：%s\n\n卡密：\n%s",
		marketplaceVisibleItemName(result.Listing.Name),
		result.Quantity,
		marketplaceListingPillEffectLine(result.Listing.ListingType, result.Listing.Name),
		marketplaceSecretVerificationLine(result.Listing.ListingType, result.Listing.SecretSource),
		result.GrossAmount,
		result.PurchaseIDText(),
		textfmt.Copyable(strings.Join(result.Codes, "\n")),
	)
}

func marketplaceSellerDealNoticeText(result marketplacePurchaseResult) string {
	buyerName := textfmt.TelegramNameMention(result.BuyerID, result.BuyerName, marketplaceDisplayNameMaxLen)
	buyerLine := fmt.Sprintf("买家：%s（Telegram ID：%d）\n", buyerName, result.BuyerID)
	secretLine := result.SellerSecretPreviewText()
	if secretLine != "" {
		secretLine = "\n已售卡密（脱敏）：\n" + secretLine
	} else if result.Listing.ListingType == spiritfire.ListingType {
		secretLine = "\n异火已转移，买回需重新掌控。"
	}
	return fmt.Sprintf(
		"🛒 交易行成交\n\n商品：%s x%d\n%s%s成交额：%d 积分\n手续费：%d\n实收：%d 积分\n订单：%s%s",
		marketplaceVisibleItemName(result.Listing.Name),
		result.Quantity,
		marketplaceListingPillEffectLine(result.Listing.ListingType, result.Listing.Name),
		buyerLine,
		result.GrossAmount,
		result.FeeAmount,
		result.SellerAmount,
		result.PurchaseIDText(),
		secretLine,
	)
}

func marketplaceBuyPointDescription(itemName string, quantity int) string {
	return fmt.Sprintf("交易行购买【%s】x%d", marketplaceVisibleItemName(itemName), quantity)
}

func marketplaceSellPointDescription(itemName string, quantity int, feeAmount int) string {
	return fmt.Sprintf("交易行售出【%s】x%d，手续费 %d", marketplaceVisibleItemName(itemName), quantity, feeAmount)
}

func marketplaceBuyErrorText(err error) string {
	if errors.Is(err, storage.ErrMarketplaceUnverifiedSecret) {
		return "❌ 卡密来源无法通过系统校验，交易已中止，请换其他商品或联系卖家。"
	}
	if err == nil {
		return "❌ 购买失败，请稍后再试。"
	}
	if storage.IsUniqueConstraintError(err) {
		return "❌ 商品库存刚刚被其他道友抢先锁定，请刷新交易行后重试。"
	}
	switch marketplaceErrorCode(err) {
	case "MARKETPLACE_LISTING_NOT_FOUND":
		return "❌ 商品不存在或已下架。"
	case "MARKETPLACE_SELF_BUY":
		return "❌ 不能购买自己上架的商品。"
	case "MARKETPLACE_OUT_OF_STOCK":
		return "❌ 商品库存已空。"
	case "MARKETPLACE_QUANTITY_TOO_LARGE":
		return marketplaceBuyQuantityTooLargeText()
	case "MARKETPLACE_INVALID_PRICE":
		return "❌ 商品价格异常，交易已中止。"
	case "MARKETPLACE_INVALID_TYPE":
		return "❌ 商品类型异常，交易已中止。"
	case "MARKETPLACE_SELLER_MISMATCH":
		return "❌ 商品卖家数据异常，已暂停交易并通知管理员核查。"
	case "MARKETPLACE_VERIFIED_SECRET_INVALID":
		return "❌ 系统已校验卡密当前不可用，交易已中止，请换其他商品或联系卖家。"
	case "POINTS_NOT_ENOUGH":
		return "❌ 积分不足，无法购买该商品。"
	default:
		return "❌ 购买失败，请稍后再试。"
	}
}

func marketplaceBuyErrorShouldLog(err error) bool {
	if err == nil {
		return false
	}
	if storage.IsUniqueConstraintError(err) {
		return false
	}
	switch marketplaceErrorCode(err) {
	case "MARKETPLACE_LISTING_NOT_FOUND",
		"MARKETPLACE_SELF_BUY",
		"MARKETPLACE_OUT_OF_STOCK",
		"MARKETPLACE_QUANTITY_TOO_LARGE",
		"MARKETPLACE_VERIFIED_SECRET_INVALID",
		"MARKETPLACE_UNVERIFIED_SECRET",
		"POINTS_NOT_ENOUGH":
		return false
	default:
		return true
	}
}

func shouldConfirmMarketplaceBuy(listingID uint, buyQty int) bool {
	if buyQty > 1 {
		return true
	}
	var listing model.MarketplaceListing
	if err := marketplaceActiveListingQuery(storage.DB.Select("price"), time.Now()).Where("id = ?", listingID).First(&listing).Error; err != nil {
		// 查询失败时按需要二次确认处理（fail-safe）：高价支付确认环节宁可
		// 多弹一次确认，也不要因读取异常而静默跳过。后续真正成交仍会复核。
		return true
	}
	return listing.Price*buyQty >= marketplaceConfirmPrice
}

func marketplaceBuyConfirmText(listing model.MarketplaceListing, buyQty int, stock int64, buyerID int64) (string, error) {
	if buyerID != 0 && listing.SellerID == buyerID {
		return "", storage.ErrMarketplaceSelfBuy
	}
	if listing.Price < marketplaceMinUnitPrice || listing.Price > marketplaceMaxPrice {
		return "", storage.ErrMarketplaceInvalidPrice
	}
	listingType, err := MarketplaceListingTypeForPurchase(listing.ListingType)
	if err != nil {
		return "", err
	}
	var hint string
	if listingType == spiritfire.ListingType {
		hint = "\n购买仅转移异火，需另行掌控才能启用。"
	}
	return fmt.Sprintf(
		"🛒 交易行购买确认\n\n商品：%s\n%s%s类型：%s\n单价：%d\n数量：%d\n总价：%d 积分\n库存：%d%s\n\n确认购买请回复："+textfmt.Copyable("确认购买商品")+"\n取消请回复："+textfmt.Copyable("取消"),
		marketplaceVisibleItemName(listing.Name),
		marketplaceListingPillEffectLine(listingType, listing.Name),
		marketplaceSecretVerificationLine(listingType, listing.SecretSource),
		marketplaceTypeText(listingType),
		listing.Price,
		buyQty,
		listing.Price*buyQty,
		stock,
		hint,
	), nil
}

func marketplaceVerifiedSecretUsableTx(tx *gorm.DB, secret model.MarketplaceSecret) (bool, error) {
	if secret.TokenRefID == 0 || secret.CodeHash == "" {
		return false, nil
	}
	var codeModel interface{}
	switch marketplaceSecretSource(secret.TokenSource) {
	case marketplaceSecretSourceBotInvite:
		codeModel = &model.InviteCode{}
	case marketplaceSecretSourceBotRenew:
		codeModel = &model.RenewCode{}
	default:
		return false, storage.ErrMarketplaceUnverifiedSecret
	}
	var code struct {
		IsUsed      bool
		Source      string
		OwnerUserID int64
	}
	err := tx.Model(codeModel).Select("is_used", "source", "owner_user_id").Where("id = ? AND code_hash = ?", secret.TokenRefID, secret.CodeHash).Take(&code).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !code.IsUsed && storage.CheckCodeOwnership(code.Source, code.OwnerUserID, secret.SellerID) == nil, nil
}

type marketplacePurchaseResult struct {
	Codes            []string
	PurchasePreviews []string
	Listing          model.MarketplaceListing
	BuyerID          int64
	BuyerName        string
	PurchaseIDs      []uint
	Quantity         int
	GrossAmount      int
	FeeAmount        int
	SellerAmount     int
}

func (r marketplacePurchaseResult) PurchaseIDText() string {
	if len(r.PurchaseIDs) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(r.PurchaseIDs))
	for _, id := range r.PurchaseIDs {
		parts = append(parts, fmt.Sprintf("#%d", id))
	}
	return strings.Join(parts, ", ")
}

func (r marketplacePurchaseResult) SellerSecretPreviewText() string {
	if r.Listing.ListingType == spiritfire.ListingType || r.Listing.ListingType == marketplaceTypeInventory || len(r.PurchasePreviews) == 0 {
		return ""
	}
	lines := make([]string, 0, len(r.PurchasePreviews))
	for i, preview := range r.PurchasePreviews {
		orderText := "订单 -"
		if i < len(r.PurchaseIDs) {
			orderText = fmt.Sprintf("订单 #%d", r.PurchaseIDs[i])
		}
		lines = append(lines, fmt.Sprintf("%s｜%s", orderText, marketplaceDisplayText(preview, marketplaceDisplayPreviewMaxLen, "-")))
	}
	return strings.Join(lines, "\n")
}

func createMarketplacePurchaseInTx(tx *gorm.DB, purchase *model.MarketplacePurchase) error {
	if tx == nil || purchase == nil {
		return fmt.Errorf("MARKETPLACE_PURCHASE_INVALID")
	}
	entry := *purchase
	entry.ItemName = marketplaceDisplayText(entry.ItemName, marketplaceMaxNameLen, "-")
	entry.CodePreview = textfmt.FormatPlainValue(entry.CodePreview)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("MARKETPLACE_PURCHASE_CREATE_MISSED")
	}
	purchase.ID = entry.ID
	return nil
}

func purchaseMarketplaceListing(buyerID int64, listingID uint, buyQty int, buyerTelegramName string) (marketplacePurchaseResult, error) {
	if buyerID == 0 || listingID == 0 || buyQty <= 0 {
		return marketplacePurchaseResult{}, storage.ErrInvalidMarketplaceListing
	}
	if buyQty > marketplaceMaxBuyQuantity {
		return marketplacePurchaseResult{}, storage.ErrMarketplaceQuantityTooLarge
	}

	var listing model.MarketplaceListing
	codes := make([]string, 0, buyQty)
	purchaseIDs := make([]uint, 0, buyQty)
	purchasePreviews := make([]string, 0, buyQty)
	totalQuantity := 0
	grossAmount := 0
	feeAmount := 0
	sellerAmount := 0
	invalidSecretID := uint(0)
	var buyerName string

	runTx := func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		if err := marketplaceActiveListingQuery(tx, time.Now()).Where("id = ?", listingID).
			First(&listing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrMarketplaceListingNotFound
			}
			return err
		}
		if err := validateMarketplaceListingSellerConsistencyTx(tx, listing); err != nil {
			return err
		}
		if listing.SellerID == buyerID {
			return storage.ErrMarketplaceSelfBuy
		}

		if listing.Price < marketplaceMinUnitPrice || listing.Price > marketplaceMaxPrice {
			return storage.ErrMarketplaceInvalidPrice
		}
		if err := validateMarketplaceListingAsset(listing); err != nil {
			return err
		}

		secrets := make([]model.MarketplaceSecret, 0, buyQty)
		for len(secrets) < buyQty {
			var secret model.MarketplaceSecret
			if err := tx.Where("listing_id = ? AND status = ?", listingID, marketplaceSecretAvailable).
				Order("id ASC").
				First(&secret).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return storage.ErrMarketplaceOutOfStock
				}
				return err
			}
			if listing.ListingType == marketplaceTypeSecret {
				if marketplaceSecretSource(secret.TokenSource) == marketplaceSecretSourceThirdParty {
					invalidSecretID = secret.ID
					return storage.ErrMarketplaceUnverifiedSecret
				}
				usable, err := marketplaceVerifiedSecretUsableTx(tx, secret)
				if err != nil {
					return err
				}
				if !usable {
					invalidSecretID = secret.ID
					return storage.ErrMarketplaceVerifiedInvalid
				}
				if err := transferMarketplaceCodeOwnerInTx(tx, secret, buyerID); err != nil {
					return err
				}
			}

			now := time.Now()
			res := tx.Model(&model.MarketplaceSecret{}).
				Where("id = ? AND status = ?", secret.ID, marketplaceSecretAvailable).
				Updates(map[string]interface{}{
					"status":   marketplaceSecretSold,
					"buyer_id": buyerID,
					"sold_at":  &now,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return storage.ErrMarketplaceOutOfStock
			}
			secrets = append(secrets, secret)
		}

		totalQuantity = buyQty
		grossAmount = listing.Price * buyQty
		feeAmount = calculateMarketplaceFee(grossAmount)
		sellerAmount = grossAmount - feeAmount

		if listing.ListingType == spiritfire.ListingType {
			if buyQty != 1 {
				return storage.ErrMarketplaceOutOfStock
			}
			if err := spiritfire.TransferInTx(tx, listing, buyerID, time.Now()); err != nil {
				return err
			}
		} else if listing.ListingType == marketplaceTypeInventory {
			if err := game.GardenGrantInventoryInTx(tx, buyerID, listing.ItemName, totalQuantity); err != nil {
				return err
			}
		} else {
			for _, secret := range secrets {
				plainCode, err := decryptMarketplaceSecret(secret.CodeEnc)
				if err != nil {
					return err
				}
				codes = append(codes, plainCode)
			}
		}

		if err := storage.ApplyPointDeltaInTx(
			tx,
			buyerID,
			-grossAmount,
			"marketplace_buy",
			marketplaceBuyPointDescription(listing.Name, buyQty),
			"marketplace",
			fmt.Sprintf("%d", listing.ID),
		); err != nil {
			return err
		}

		if sellerAmount > 0 {
			if err := storage.ApplyPointDeltaInTx(
				tx,
				listing.SellerID,
				sellerAmount,
				"marketplace_sell",
				marketplaceSellPointDescription(listing.Name, buyQty, feeAmount),
				"marketplace",
				fmt.Sprintf("%d", listing.ID),
			); err != nil {
				return err
			}
		}

		if feeAmount > 0 {
			if _, _, err := storage.AddPointsToFusionPoolInTx(tx, feeAmount); err != nil {
				return err
			}
		}

		remainingFee := feeAmount
		for i, secret := range secrets {
			remainingItems := len(secrets) - i
			rowFee := 0
			if remainingFee > 0 && remainingItems > 0 {
				rowFee = remainingFee / remainingItems
				if remainingFee%remainingItems != 0 {
					rowFee++
				}
				remainingFee -= rowFee
			}
			rowSellerAmount := listing.Price - rowFee
			purchase := model.MarketplacePurchase{
				ListingID:    listing.ID,
				SecretID:     secret.ID,
				SellerID:     listing.SellerID,
				BuyerID:      buyerID,
				ItemName:     listing.Name,
				DeliveryType: listing.ListingType,
				Quantity:     1,
				Price:        listing.Price,
				GrossAmount:  listing.Price,
				FeeAmount:    rowFee,
				SellerAmount: rowSellerAmount,
				Status:       "paid",
				CodePreview:  secret.Preview,
			}
			if err := createMarketplacePurchaseInTx(tx, &purchase); err != nil {
				return err
			}
			purchaseIDs = append(purchaseIDs, purchase.ID)
			purchasePreviews = append(purchasePreviews, purchase.CodePreview)
		}

		res := tx.Model(&model.MarketplaceListing{}).
			Where("id = ? AND status = ?", listing.ID, marketplaceStatusActive).
			UpdateColumn("sold_count", gorm.Expr("sold_count + ?", buyQty))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("MARKETPLACE_SOLD_COUNT_UPDATE_MISSED")
		}

		var remainingAvailable int64
		if err := tx.Model(&model.MarketplaceSecret{}).
			Where("listing_id = ? AND status = ?", listing.ID, marketplaceSecretAvailable).
			Count(&remainingAvailable).Error; err != nil {
			return err
		}
		if remainingAvailable == 0 {
			closeRes := tx.Model(&model.MarketplaceListing{}).
				Where("id = ? AND status = ?", listing.ID, marketplaceStatusActive).
				Update("status", marketplaceStatusClosed)
			if closeRes.Error != nil {
				return closeRes.Error
			}
			if closeRes.RowsAffected == 0 {
				return fmt.Errorf("MARKETPLACE_SOLD_OUT_CLOSE_MISSED")
			}
		}
		storage.RefreshUserDisplayNameInTx(tx, &model.User{TelegramID: buyerID}, buyerTelegramName)
		buyerName = storage.GroupNameIn(tx, buyerID, "")
		return nil
	}

	err := storage.RunFusionPoolLockedTransaction(runTx)
	if err != nil {
		if invalidSecretID != 0 && (errors.Is(err, storage.ErrMarketplaceVerifiedInvalid) || errors.Is(err, storage.ErrMarketplaceUnverifiedSecret)) {
			if quarantineErr := quarantineMarketplaceInvalidSecret(storage.DB, listingID, invalidSecretID); quarantineErr != nil {
				log.Printf("⚠️ 交易行异常卡密暂停商品失败: listing=%d secret=%d err=%s", listingID, invalidSecretID, textfmt.FormatPlainError(quarantineErr))
			}
		}
		return marketplacePurchaseResult{}, err
	}

	return marketplacePurchaseResult{
		Codes:            codes,
		PurchasePreviews: purchasePreviews,
		Listing:          listing,
		BuyerID:          buyerID,
		BuyerName:        buyerName,
		PurchaseIDs:      purchaseIDs,
		Quantity:         totalQuantity,
		GrossAmount:      grossAmount,
		FeeAmount:        feeAmount,
		SellerAmount:     sellerAmount,
	}, nil
}

func transferMarketplaceCodeOwnerInTx(tx *gorm.DB, secret model.MarketplaceSecret, buyerID int64) error {
	if secret.TokenRefID == 0 || secret.CodeHash == "" || buyerID == 0 {
		return storage.ErrMarketplaceVerifiedInvalid
	}

	var codeModel interface{}
	switch marketplaceSecretSource(secret.TokenSource) {
	case marketplaceSecretSourceBotRenew:
		codeModel = &model.RenewCode{}
	case marketplaceSecretSourceBotInvite:
		codeModel = &model.InviteCode{}
	default:
		return storage.ErrMarketplaceUnverifiedSecret
	}
	res := tx.Model(codeModel).
		Where("id = ? AND code_hash = ? AND is_used = ? AND (COALESCE(owner_user_id, 0) = 0 OR owner_user_id = ?)", secret.TokenRefID, secret.CodeHash, false, secret.SellerID).
		Updates(map[string]interface{}{"owner_user_id": buyerID, "source": gorm.Expr("CASE WHEN COALESCE(source, '') = '' THEN ? ELSE source END", storage.CodeSourceMarketplace)})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return storage.ErrMarketplaceVerifiedInvalid
	}
	return nil
}

func quarantineMarketplaceInvalidSecret(db *gorm.DB, listingID uint, secretID uint) error {
	if db == nil || listingID == 0 || secretID == 0 {
		return storage.ErrMarketplaceListingNotFound
	}
	return db.Transaction(func(tx *gorm.DB) error {
		secretRes := tx.Model(&model.MarketplaceSecret{}).
			Where("id = ? AND listing_id = ? AND status = ?", secretID, listingID, marketplaceSecretAvailable).
			Update("status", marketplaceSecretClosed)
		if secretRes.Error != nil {
			return secretRes.Error
		}

		listingRes := tx.Model(&model.MarketplaceListing{}).
			Where("id = ? AND status = ?", listingID, marketplaceStatusActive).
			Update("status", marketplaceStatusReview)
		if listingRes.Error != nil {
			return listingRes.Error
		}
		if listingRes.RowsAffected == 0 && secretRes.RowsAffected == 0 {
			return storage.ErrMarketplaceListingNotFound
		}
		return nil
	})
}
