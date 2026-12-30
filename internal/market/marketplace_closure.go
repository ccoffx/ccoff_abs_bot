package market

import (
	"errors"
	"fmt"
	"log"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleMarketplaceClose(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) {
	listingID, ok := parseMarketplaceID(text, "下架商品")
	if !ok {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("下架商品 商品ID"))
		return
	}

	refundQty, listing, err := closeMarketplaceListingScopedWithAudit(storage.DB, msg.From.ID, listingID, true, 0, "")
	if err != nil {
		if errors.Is(err, storage.ErrMarketplaceCloseNotFound) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 未找到可下架的本人商品。")
			return
		}
		if errors.Is(err, storage.ErrMarketplaceSellerMismatch) {
			handleMarketplaceSellerMismatch(bot, listingID, "manual_close")
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品卖家数据异常，已暂停交易并通知管理员核查。")
			return
		}
		if errors.Is(err, storage.ErrMarketplaceInvalidType) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 商品类型异常，已中止下架，请联系管理员核查。")
			return
		}
		log.Printf("⚠️ 交易行商品下架失败: seller=%d listing=%d err=%s", msg.From.ID, listingID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 下架失败，请稍后再试。")
		return
	}
	if listing.ListingType == spiritfire.ListingType {
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 异火商品 #%d 已下架，【%s】已解除锁定，已掌控的异火可重新启用。", listing.ID, listing.Name))
		return
	}
	if refundQty > 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 已下架交易行商品 #%d，未售出的背包物品 x%d 已退回乾坤袋。", listingID, refundQty))
		return
	}
	telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 已下架交易行商品 #%d，未售出的卡密不会继续出售。", listingID))
}

type marketplaceForceCloseResult struct {
	Listing        model.MarketplaceListing
	RefundQuantity int
}

func closeMarketplaceListingInTx(db *gorm.DB, sellerID int64, listingID uint) (int, error) {
	return closeMarketplaceListingScoped(db, sellerID, listingID, true)
}

func closeMarketplaceListingByID(db *gorm.DB, listingID uint) (int, error) {
	return closeMarketplaceListingScoped(db, 0, listingID, false)
}

func forceCloseMarketplaceListingInTx(db *gorm.DB, actorID int64, listingID uint, reason string) (marketplaceForceCloseResult, error) {
	refundQty, listing, err := closeMarketplaceListingScopedWithAudit(db, 0, listingID, false, actorID, reason)
	if err != nil {
		return marketplaceForceCloseResult{}, err
	}
	return marketplaceForceCloseResult{
		Listing:        listing,
		RefundQuantity: refundQty,
	}, nil
}

func notifyMarketplaceForceClosedSeller(bot *tgbotapi.BotAPI, result marketplaceForceCloseResult, reason string, actorID int64) {
	if bot == nil || result.Listing.SellerID == 0 || result.Listing.SellerID == actorID {
		return
	}
	extra := "未售卡密已停止出售。"
	if result.Listing.ListingType == spiritfire.ListingType {
		extra = "异火已解除上架锁定，掌控后可启用。"
	}
	if result.Listing.ListingType == marketplaceTypeInventory {
		extra = fmt.Sprintf("未售背包物品已退回乾坤袋，数量：%d。", result.RefundQuantity)
	}
	sendPlainTextNoMarkdown(bot, result.Listing.SellerID, fmt.Sprintf(
		"⚠️ 交易行商品 #%d 已由超级管理员强制下架。\n\n商品：%s\n%s\n原因：%s",
		result.Listing.ID,
		marketplaceVisibleItemName(result.Listing.Name),
		extra,
		textfmt.FormatPlainValue(reason),
	))
}

type marketplaceSellerGroup struct {
	SellerID int64
	Count    int64
}

func validateMarketplaceListingSellerConsistencyTx(tx *gorm.DB, listing model.MarketplaceListing) error {
	if tx == nil || listing.ID == 0 || listing.SellerID == 0 {
		return storage.ErrMarketplaceSellerMismatch
	}

	var groups []marketplaceSellerGroup
	if err := tx.Model(&model.MarketplaceSecret{}).
		Select("seller_id, COUNT(*) AS count").
		Where("listing_id = ?", listing.ID).
		Group("seller_id").
		Find(&groups).Error; err != nil {
		return err
	}
	if !marketplaceSellerGroupsMatchListing(listing.SellerID, groups) {
		log.Printf("⚠️ 交易行商品卖家数据不一致: listing=%d listing_seller=%d secret_seller_groups=%s",
			listing.ID, listing.SellerID, marketplaceSecretSellerGroupsLogText(groups))
		return storage.ErrMarketplaceSellerMismatch
	}
	return nil
}

func marketplaceSellerGroupsMatchListing(listingSellerID int64, groups []marketplaceSellerGroup) bool {
	return listingSellerID != 0 &&
		len(groups) == 1 &&
		groups[0].SellerID == listingSellerID &&
		groups[0].Count > 0
}

func marketplaceSecretSellerGroupsLogText(groups []marketplaceSellerGroup) string {
	if len(groups) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(groups))
	for _, group := range groups {
		parts = append(parts, fmt.Sprintf("%d:%d", group.SellerID, group.Count))
	}
	return strings.Join(parts, ",")
}

func handleMarketplaceSellerMismatch(bot *tgbotapi.BotAPI, listingID uint, context string) {
	if err := quarantineMarketplaceListingForReview(storage.DB, listingID); err != nil {
		log.Printf("⚠️ 暂停异常交易行商品失败: listing=%d context=%s err=%s", listingID, textfmt.FormatPlainValue(context), textfmt.FormatPlainError(err))
		return
	}
	log.Printf("⚠️ 已暂停异常交易行商品: listing=%d context=%s", listingID, textfmt.FormatPlainValue(context))
	telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf(
		"⚠️ 交易行商品 #%d 卖家数据不一致，已暂停交易。\n\n场景：%s\n请核查 marketplace_listings.seller_id 与 marketplace_secrets.seller_id 后人工处理库存/积分。",
		listingID,
		textfmt.FormatPlainValue(context),
	))
}

func quarantineMarketplaceListingForReview(db *gorm.DB, listingID uint) error {
	if db == nil {
		return fmt.Errorf("DB_NOT_READY")
	}
	if listingID == 0 {
		return storage.ErrMarketplaceListingNotFound
	}
	res := db.Model(&model.MarketplaceListing{}).
		Where("id = ? AND status = ?", listingID, marketplaceStatusActive).
		Update("status", marketplaceStatusReview)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return storage.ErrMarketplaceListingNotFound
	}
	return nil
}

func closeMarketplaceListingScoped(db *gorm.DB, sellerID int64, listingID uint, requireSeller bool) (int, error) {
	refundQty, _, err := closeMarketplaceListingScopedWithAudit(db, sellerID, listingID, requireSeller, 0, "")
	if err != nil {
		return 0, err
	}
	return refundQty, nil
}

func closeMarketplaceListingScopedWithAudit(db *gorm.DB, sellerID int64, listingID uint, requireSeller bool, auditActorID int64, auditReason string) (int, model.MarketplaceListing, error) {
	if db == nil {
		return 0, model.MarketplaceListing{}, fmt.Errorf("DB_NOT_READY")
	}

	refundQty := 0
	var closedListing model.MarketplaceListing
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		txRefundQty := 0
		var listing model.MarketplaceListing
		query := tx.Where("id = ? AND status = ?", listingID, marketplaceStatusActive)
		if requireSeller {
			query = query.Where("seller_id = ?", sellerID)
		}
		if err := query.First(&listing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrMarketplaceCloseNotFound
			}
			return err
		}
		if err := validateMarketplaceListingSellerConsistencyTx(tx, listing); err != nil {
			return err
		}
		if err := validateMarketplaceListingAsset(listing); err != nil {
			return err
		}

		update := tx.Model(&model.MarketplaceListing{}).
			Where("id = ? AND status = ?", listingID, marketplaceStatusActive)
		if requireSeller {
			update = update.Where("seller_id = ?", sellerID)
		}
		res := update.Update("status", marketplaceStatusClosed)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrMarketplaceCloseNotFound
		}

		var availableCount int64
		if err := tx.Model(&model.MarketplaceSecret{}).
			Where("listing_id = ? AND status = ?", listing.ID, marketplaceSecretAvailable).
			Count(&availableCount).Error; err != nil {
			return err
		}
		if listing.ListingType == marketplaceTypeInventory {
			txRefundQty = int(availableCount)
			if txRefundQty > 0 {
				if err := game.GardenGrantInventoryInTx(tx, listing.SellerID, listing.ItemName, txRefundQty); err != nil {
					return err
				}
			}
		}
		if listing.ListingType == spiritfire.ListingType {
			if err := spiritfire.UnlockListingInTx(tx, listing.ID); err != nil {
				return err
			}
		}
		secretRes := tx.Model(&model.MarketplaceSecret{}).
			Where("listing_id = ? AND status = ?", listing.ID, marketplaceSecretAvailable).
			Update("status", marketplaceSecretClosed)
		if secretRes.Error != nil {
			return secretRes.Error
		}
		if secretRes.RowsAffected != availableCount {
			return fmt.Errorf("marketplace close available units changed: listing=%d expected=%d actual=%d", listing.ID, availableCount, secretRes.RowsAffected)
		}
		if auditActorID != 0 {
			if err := storage.WriteAuditLogInTx(
				tx,
				auditActorID,
				"FORCE_CLOSE_MARKETPLACE_LISTING",
				fmt.Sprintf("%d", listing.ID),
				0,
				fmt.Sprintf("超级管理员强制下架交易行商品，seller=%d price=%d refund_qty=%d reason=%s", listing.SellerID, listing.Price, txRefundQty, textfmt.FormatPlainValue(auditReason)),
			); err != nil {
				return err
			}
		}
		refundQty = txRefundQty
		closedListing = listing
		return nil
	})
	if err != nil {
		return 0, model.MarketplaceListing{}, err
	}
	return refundQty, closedListing, nil
}
