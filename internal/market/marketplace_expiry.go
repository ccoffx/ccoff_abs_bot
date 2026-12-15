package market

import (
	"errors"
	"fmt"
	"log"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func StartMarketplaceExpiryScheduler(bot *tgbotapi.BotAPI) {
	go func() {
		var sweep marketplaceExpirySweep
		sweep.run(bot, time.Now())

		ticker := time.NewTicker(marketplaceExpirySweepInterval)
		defer ticker.Stop()
		for now := range ticker.C {
			sweep.run(bot, now)
		}
	}()

	log.Println("✅ 交易行自动下架调度器已启动：每分钟巡检过期商品")
}

// Keep the cursor local to the scheduler. A full batch of unclosable
// listings must not prevent later refunds. Retry failures on the next pass.
type marketplaceExpirySweep struct{ afterID uint }

func (s *marketplaceExpirySweep) run(bot *tgbotapi.BotAPI, now time.Time) {
	if storage.DB == nil {
		return
	}

	var listings []model.MarketplaceListing
	if err := storage.DB.
		Where("status = ? AND (expires_at IS NULL OR julianday(expires_at) <= julianday(?))", marketplaceStatusActive, now).
		Where("id > ?", s.afterID).Order("id ASC").
		Limit(marketplaceExpirySweepBatchSize).
		Find(&listings).Error; err != nil {
		log.Printf("⚠️ 查询过期交易行商品失败: err=%s", textfmt.FormatPlainError(err))
		return
	}

	s.afterID = 0
	if len(listings) == marketplaceExpirySweepBatchSize {
		s.afterID = listings[len(listings)-1].ID
	}
	for _, listing := range listings {
		var availableCount int64
		if err := storage.DB.Model(&model.MarketplaceSecret{}).
			Where("listing_id = ? AND status = ?", listing.ID, marketplaceSecretAvailable).
			Count(&availableCount).Error; err != nil {
			log.Printf("marketplace expiry stock count failed: listing=%d seller=%d err=%s", listing.ID, listing.SellerID, textfmt.FormatPlainError(err))
			continue
		}
		if availableCount == 0 {
			if _, err := closeMarketplaceListingByID(storage.DB, listing.ID); err != nil {
				if errors.Is(err, storage.ErrMarketplaceCloseNotFound) {
					continue
				}
				if errors.Is(err, storage.ErrMarketplaceSellerMismatch) {
					handleMarketplaceSellerMismatch(bot, listing.ID, "auto_expire_sold_out")
					continue
				}
				log.Printf("marketplace expiry sold-out close failed: listing=%d seller=%d err=%s", listing.ID, listing.SellerID, textfmt.FormatPlainError(err))
				continue
			}
			log.Printf("marketplace expiry sold-out listing closed without seller notice: listing=%d seller=%d expires_at=%s",
				listing.ID, listing.SellerID, marketplaceListingExpiresAtLogText(listing))
			continue
		}

		refundQty, closed, err := closeMarketplaceListingScopedWithAudit(storage.DB, 0, listing.ID, false, 0, "")
		if err != nil {
			if errors.Is(err, storage.ErrMarketplaceCloseNotFound) {
				continue
			}
			if errors.Is(err, storage.ErrMarketplaceSellerMismatch) {
				handleMarketplaceSellerMismatch(bot, listing.ID, "auto_expire")
				continue
			}
			log.Printf("⚠️ 自动下架过期交易行商品失败: listing=%d seller=%d err=%s", listing.ID, listing.SellerID, textfmt.FormatPlainError(err))
			continue
		}

		// Ownership can change between the scan and the closing transaction.
		listing = closed
		log.Printf("✅ 自动下架过期交易行商品: listing=%d seller=%d refund_qty=%d expires_at=%s",
			listing.ID, listing.SellerID, refundQty, marketplaceListingExpiresAtLogText(listing))
		if bot != nil && listing.SellerID != 0 {
			telegram.SendPlainText(bot, listing.SellerID, marketplaceExpiredCloseNoticeText(listing, refundQty))
		}
	}
}

func marketplaceExpiredCloseNoticeText(listing model.MarketplaceListing, refundQty int) string {
	if listing.ExpiresAt == nil {
		return fmt.Sprintf("交易行商品 #%d 因缺少到期时间已自动下架。退回背包物品数量：%d", listing.ID, refundQty)
	}
	if listing.ListingType == spiritfire.ListingType {
		return fmt.Sprintf("🔥 异火商品 #%d 已到期下架，【%s】已解除锁定。", listing.ID, listing.Name)
	}
	if listing.ListingType == marketplaceTypeInventory {
		return fmt.Sprintf(
			"🛒 交易行商品 #%d 已满 48 小时自动下架。\n\n商品：%s\n未售出的背包物品退回数量：%d",
			listing.ID,
			marketplaceVisibleItemName(listing.Name),
			refundQty,
		)
	}
	return fmt.Sprintf(
		"🛒 交易行商品 #%d 已满 48 小时自动下架。\n\n商品：%s\n未售出的卡密已停止出售。",
		listing.ID,
		marketplaceVisibleItemName(listing.Name),
	)
}

func marketplaceListingExpiresAt(now time.Time) time.Time {
	if now.IsZero() {
		now = time.Now()
	}
	return now.Add(marketplaceListingTTL)
}

func marketplaceListingExpiresAtPtr(now time.Time) *time.Time {
	expiresAt := marketplaceListingExpiresAt(now)
	return &expiresAt
}

func marketplaceActiveListingQuery(db *gorm.DB, now time.Time) *gorm.DB {
	if now.IsZero() {
		now = time.Now()
	}
	return db.Where("status = ?", marketplaceStatusActive).
		Where("julianday(expires_at) > julianday(?)", now)
}

func MarketplaceListingExpired(listing model.MarketplaceListing, now time.Time) bool {
	if listing.ExpiresAt == nil {
		return true
	}
	if now.IsZero() {
		now = time.Now()
	}
	return !listing.ExpiresAt.After(now)
}

func marketplaceEffectiveStatusText(listing model.MarketplaceListing, now time.Time) string {
	if listing.Status == marketplaceStatusActive && MarketplaceListingExpired(listing, now) {
		return "已到期"
	}
	return marketplaceStatusText(listing.Status)
}

func marketplaceListingRemainingText(listing model.MarketplaceListing, now time.Time) string {
	if listing.ExpiresAt == nil {
		return "到期时间异常"
	}
	if now.IsZero() {
		now = time.Now()
	}
	if !listing.ExpiresAt.After(now) {
		return "已到期，等待自动下架"
	}
	return marketplaceDurationText(listing.ExpiresAt.Sub(now))
}

func marketplaceDurationText(d time.Duration) string {
	if d <= 0 {
		return "已到期"
	}
	minutes := int(d / time.Minute)
	if d%time.Minute != 0 {
		minutes++
	}
	if minutes < 60 {
		return fmt.Sprintf("%d分钟", minutes)
	}
	hours := minutes / 60
	remainingMinutes := minutes % 60
	if hours < 24 {
		if remainingMinutes == 0 {
			return fmt.Sprintf("%d小时", hours)
		}
		return fmt.Sprintf("%d小时%d分钟", hours, remainingMinutes)
	}
	days := hours / 24
	remainingHours := hours % 24
	if remainingHours == 0 {
		return fmt.Sprintf("%d天", days)
	}
	return fmt.Sprintf("%d天%d小时", days, remainingHours)
}

func marketplaceListingExpiresAtLogText(listing model.MarketplaceListing) string {
	if listing.ExpiresAt == nil {
		return "-"
	}
	return listing.ExpiresAt.Format(time.RFC3339)
}
