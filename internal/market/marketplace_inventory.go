package market

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
)

func createMarketplaceInventoryListing(sellerID int64, sellerName string, itemName string, price int, quantity int) (uint, error) {
	itemName = strings.TrimSpace(itemName)
	if sellerID == 0 || !validMarketplaceInventoryItemName(itemName) || price < marketplaceMinUnitPrice || price > marketplaceMaxPrice || quantity <= 0 || quantity > marketplaceMaxInventoryUnits {
		return 0, storage.ErrInvalidMarketplaceListing
	}

	var listingID uint
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var txListingID uint
		var seller model.User
		if err := tx.Select("telegram_id", "nickname", "display_name").
			Where("telegram_id = ?", sellerID).
			First(&seller).Error; err != nil {
			return err
		}
		storage.RefreshUserDisplayNameInTx(tx, &seller, sellerName)
		if strings.TrimSpace(sellerName) == "" {
			sellerName = seller.GroupDisplayLabel()
		}

		if originalValue, ok := marketplaceInventoryOriginalValue(itemName); ok {
			if err := marketplacePricingForValue(originalValue).validate(price); err != nil {
				return err
			}
		}

		res := tx.Model(&model.Inventory{}).
			Where("user_id = ? AND item_name = ? AND quantity >= ?", sellerID, itemName, quantity).
			UpdateColumn("quantity", gorm.Expr("quantity - ?", quantity))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrMarketplaceInventoryNotEnough
		}

		listing := model.MarketplaceListing{
			SellerID:    sellerID,
			SellerName:  marketplaceStoredSellerName(sellerName),
			Name:        itemName,
			ListingType: marketplaceTypeInventory,
			ItemName:    itemName,
			Price:       price,
			Status:      marketplaceStatusActive,
			ExpiresAt:   marketplaceListingExpiresAtPtr(time.Now()),
		}
		if err := createMarketplaceListingInTx(tx, &listing); err != nil {
			return err
		}
		txListingID = listing.ID

		for i := 0; i < quantity; i++ {
			if err := createMarketplaceSecretInTx(tx, &model.MarketplaceSecret{
				ListingID: listing.ID,
				SellerID:  sellerID,
				CodeHash:  fmt.Sprintf("inventory:%d:%d:%d", sellerID, listing.ID, i+1),
				CodeEnc:   marketplaceTypeInventory,
				Preview:   itemName,
				Status:    marketplaceSecretAvailable,
			}); err != nil {
				return err
			}
		}
		listingID = txListingID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return listingID, nil
}

func sendMarketplaceInventoryChoices(bot *tgbotapi.BotAPI, chatID int64, userID int64) {
	var items []model.Inventory
	if err := storage.DB.Where("user_id = ? AND quantity > 0", userID).Order("item_name asc").Find(&items).Error; err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 读取乾坤袋失败，请稍后再试。")
		return
	}
	if len(items) == 0 {
		telegram.SendPlainText(bot, chatID, "乾坤袋中暂无可上架物品。")
		return
	}

	var b strings.Builder
	b.WriteString("从背包上架：请发送要上架的物品名称，" + marketplaceInventoryItemNameRequirementText + "。\n\n当前乾坤袋：\n")
	for _, item := range items {
		line := fmt.Sprintf("- %s x%d", marketplaceVisibleItemName(item.ItemName), item.Quantity)
		if effect := game.PillEffectSummary(item.ItemName); effect != "" {
			line += "｜" + effect
		}
		b.WriteString(line + "\n")
	}
	telegram.SendPlainText(bot, chatID, strings.TrimSpace(b.String()))
}

func marketplaceErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrInvalidMarketplaceListing):
		return "INVALID_MARKETPLACE_LISTING"
	case errors.Is(err, storage.ErrMarketplaceDuplicateSecret):
		return "MARKETPLACE_DUPLICATE_SECRET"
	case errors.Is(err, storage.ErrMarketplaceInventoryNotEnough):
		return "MARKETPLACE_INVENTORY_NOT_ENOUGH"
	case errors.Is(err, storage.ErrMarketplaceListingNotFound):
		return "MARKETPLACE_LISTING_NOT_FOUND"
	case errors.Is(err, storage.ErrMarketplaceSelfBuy):
		return "MARKETPLACE_SELF_BUY"
	case errors.Is(err, storage.ErrMarketplaceOutOfStock):
		return "MARKETPLACE_OUT_OF_STOCK"
	case errors.Is(err, storage.ErrMarketplaceQuantityTooLarge):
		return "MARKETPLACE_QUANTITY_TOO_LARGE"
	case errors.Is(err, storage.ErrMarketplaceInvalidPrice):
		return "MARKETPLACE_INVALID_PRICE"
	case errors.Is(err, storage.ErrMarketplaceInvalidType):
		return "MARKETPLACE_INVALID_TYPE"
	case errors.Is(err, storage.ErrMarketplaceRealmTooLow):
		return "MARKETPLACE_REALM_TOO_LOW"
	case errors.Is(err, storage.ErrMarketplaceMixedSecretSource):
		return "MARKETPLACE_MIXED_SECRET_SOURCE"
	case errors.Is(err, storage.ErrMarketplaceVerifiedInvalid):
		return "MARKETPLACE_VERIFIED_SECRET_INVALID"
	case errors.Is(err, storage.ErrMarketplaceUnverifiedSecret):
		return "MARKETPLACE_UNVERIFIED_SECRET"
	case errors.Is(err, storage.ErrMarketplaceSecretOwnerMismatch):
		return "MARKETPLACE_SECRET_OWNER_MISMATCH"
	case errors.Is(err, storage.ErrMarketplacePriceBelowFloor):
		return "MARKETPLACE_PRICE_BELOW_FLOOR"
	case errors.Is(err, storage.ErrMarketplacePriceAboveCeiling):
		return "MARKETPLACE_PRICE_ABOVE_CEILING"
	case errors.Is(err, storage.ErrPointsNotEnough):
		return "POINTS_NOT_ENOUGH"
	case errors.Is(err, storage.ErrSecurityPepperNotConfigured):
		return "SECURITY_PEPPER_NOT_CONFIGURED"
	case err != nil:
		if code := knownMarketplaceErrorCode(err.Error()); code != "" {
			return code
		}
		return "UNKNOWN"
	default:
		return ""
	}
}

func knownMarketplaceErrorCode(code string) string {
	switch code {
	case "INVALID_MARKETPLACE_LISTING",
		"MARKETPLACE_DUPLICATE_SECRET",
		"MARKETPLACE_INVENTORY_NOT_ENOUGH",
		"MARKETPLACE_LISTING_NOT_FOUND",
		"MARKETPLACE_SELF_BUY",
		"MARKETPLACE_OUT_OF_STOCK",
		"MARKETPLACE_QUANTITY_TOO_LARGE",
		"MARKETPLACE_INVALID_PRICE",
		"MARKETPLACE_INVALID_TYPE",
		"MARKETPLACE_REALM_TOO_LOW",
		"MARKETPLACE_MIXED_SECRET_SOURCE",
		"MARKETPLACE_VERIFIED_SECRET_INVALID",
		"MARKETPLACE_UNVERIFIED_SECRET",
		"MARKETPLACE_SECRET_OWNER_MISMATCH",
		"MARKETPLACE_PRICE_BELOW_FLOOR",
		"MARKETPLACE_PRICE_ABOVE_CEILING",
		"POINTS_NOT_ENOUGH",
		"SECURITY_PEPPER_NOT_CONFIGURED":
		return code
	default:
		return ""
	}
}

func marketplaceCreateErrorText(err error) string {
	var priceErr *marketplacePriceError
	if errors.As(err, &priceErr) {
		return "❌ 单价超出可售范围。\n\n" + priceErr.Pricing.prompt()
	}
	if errors.Is(err, errMarketplaceNoCommonPrice) {
		return "❌ " + errMarketplaceNoCommonPrice.Error() + "。"
	}
	if errors.Is(err, errMarketplaceReferencePriceUnavailable) {
		return "❌ " + errMarketplaceReferencePriceUnavailable.Error() + "。"
	}
	if errors.Is(err, errMarketplaceNoAllowedPrice) {
		return "❌ " + errMarketplaceNoAllowedPrice.Error() + "。"
	}
	if errors.Is(err, storage.ErrMarketplaceMixedSecretSource) {
		return "❌ 同一件自由卡密商品不能混放邀请码和续期卡，请拆分后分别上架。"
	}
	if errors.Is(err, storage.ErrMarketplaceUnverifiedSecret) {
		return "❌ 交易行仅允许上架 Bot 生成的邀请码或续期卡，未识别卡密不可上架。"
	}
	if errors.Is(err, storage.ErrMarketplaceSecretOwnerMismatch) {
		return "❌ 已登记归属的卡密只能由当前持有人本人上架交易行。"
	}
	if errors.Is(err, storage.ErrMarketplacePriceBelowFloor) {
		return "❌ 上架价格过低。交易行商品价格需保持在系统原价值的 85% 及以上。"
	}
	if errors.Is(err, storage.ErrMarketplacePriceAboveCeiling) {
		return "❌ 上架价格过高。交易行商品价格不得超过系统原价值的 115%。"
	}
	if err == nil {
		return "❌ 上架失败，请稍后再试。"
	}
	if storage.IsUniqueConstraintError(err) {
		return "❌ 存在已上架或已售出的重复卡密，请更换后重试。"
	}
	switch marketplaceErrorCode(err) {
	case "MARKETPLACE_INVENTORY_NOT_ENOUGH":
		return "❌ 乾坤袋库存不足，上架失败。"
	case "SECURITY_PEPPER_NOT_CONFIGURED":
		return "❌ 系统安全密钥未配置，无法保存卡密。"
	case "MARKETPLACE_DUPLICATE_SECRET":
		return "❌ 存在已上架或已售出的重复卡密，请更换后重试。"
	case "MARKETPLACE_REALM_TOO_LOW":
		return "❌ 自由卡密上架需达到斗师境界后方可使用。"
	case "MARKETPLACE_MIXED_SECRET_SOURCE":
		return "❌ 同一件自由卡密商品不能混放 Bot 产出卡密和三方卡密，请拆分后分别上架。"
	case "MARKETPLACE_VERIFIED_SECRET_INVALID":
		return "❌ Bot 产出卡密已被使用或当前不可用，请更换后再上架。"
	case "MARKETPLACE_SECRET_OWNER_MISMATCH":
		return "❌ 已登记归属的卡密只能由当前持有人本人上架交易行。"
	case "MARKETPLACE_PRICE_BELOW_FLOOR":
		return "❌ 上架价格过低。交易行商品价格需保持在系统原价值的 85% 及以上。"
	case "MARKETPLACE_PRICE_ABOVE_CEILING":
		return "❌ 上架价格过高。交易行商品价格不得超过系统原价值的 115%。"
	default:
		return "❌ 上架失败，请稍后再试。"
	}
}
