package market

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

func handleSpiritFireListingCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "上架异火":
	default:
		return false
	}
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "上架异火请私聊 Bot 操作。")
		return true
	}
	if len(fields) != 2 && len(fields) != 3 {
		telegram.SendPlainText(bot, msg.Chat.ID, "先发送“上架异火 异火编号”查看系统参考原价和可填单价范围，再发送“上架异火 异火编号 单价”上架。编号可在“我的异火”查看。挂牌48小时，手续费沿用交易行规则。上架保留掌控，成交后掌控失效。")
		return true
	}
	id, err := strconv.ParseUint(fields[1], 10, 32)
	if err != nil || id == 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, "请输入正确的异火编号和积分单价。")
		return true
	}
	if len(fields) == 2 {
		fire, pricing, err := spiritFireListingTerms(storage.DB, msg.From.ID, uint(id), time.Now())
		if err != nil {
			telegram.SendPlainText(bot, msg.Chat.ID, "查询失败："+textfmt.FormatPlainError(err))
			return true
		}
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("🔥 %s #%d\n\n%s\n\n上架移出明日搭配，成交后掌控失效，费用不退。\n发送“上架异火 %d 单价”即可上架。", fire.Name, fire.ID, pricing.text(), fire.ID))
		return true
	}
	price, err := strconv.Atoi(fields[2])
	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, "请输入正确的异火编号和整数积分单价。")
		return true
	}
	listing, err := createSpiritFireListing(storage.DB, msg.From.ID, textfmt.GetTelegramDisplayName(msg.From), uint(id), price, time.Now())
	if err != nil {
		var priceErr *marketplacePriceError
		if errors.As(err, &priceErr) {
			telegram.SendPlainText(bot, msg.Chat.ID, marketplaceCreateErrorText(err)+fmt.Sprintf("\n发送“上架异火 %d 单价”重新定价。", id))
			return true
		}
		telegram.SendPlainText(bot, msg.Chat.ID, "上架失败："+textfmt.FormatPlainError(err))
		return true
	}
	telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("🔥 异火已锁定并上架，商品 #%d，单价%d积分，48小时有效。上架保留掌控，成交后失效。可用“下架商品 %d”取消。", listing.ID, price, listing.ID))
	notifyMarketplaceListingCreated(bot, listing.ID, 1)
	return true
}
func createSpiritFireListing(db *gorm.DB, user int64, name string, id uint, price int, now time.Time) (model.MarketplaceListing, error) {
	var listing model.MarketplaceListing
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		fire, pricing, err := spiritFireListingTerms(tx, user, id, now)
		if err != nil {
			return err
		}
		if err := pricing.validate(price); err != nil {
			return err
		}
		listing, err = insertSpiritFireListing(tx, user, name, fire, price, now)
		return err
	})
	return listing, err
}

func spiritFireListingTerms(tx *gorm.DB, user int64, id uint, now time.Time) (model.SpiritFire, marketplacePricing, error) {
	fire, err := spiritfire.Owned(tx, user, id)
	if err != nil {
		return fire, marketplacePricing{}, err
	}
	rules, err := spiritfire.RulesAt(tx, spiritfire.Day(now))
	if err != nil {
		return fire, marketplacePricing{}, err
	}
	return fire, marketplacePricingForValue(rules.Prices[fire.Grade]), nil
}

func insertSpiritFireListing(tx *gorm.DB, user int64, name string, fire model.SpiritFire, price int, now time.Time) (model.MarketplaceListing, error) {
	var account model.User
	if err := tx.Where("telegram_id = ?", user).First(&account).Error; err != nil {
		return model.MarketplaceListing{}, err
	}
	storage.RefreshUserDisplayNameInTx(tx, &account, name)
	listing := model.MarketplaceListing{SellerID: user, SellerName: marketplaceStoredSellerName(name), Name: fire.Name, ItemName: fire.Name, ListingType: spiritfire.ListingType, Price: price, Status: marketplaceStatusActive, ExpiresAt: marketplaceListingExpiresAtPtr(now)}
	if err := createMarketplaceListingInTx(tx, &listing); err != nil {
		return listing, err
	}
	if err := createMarketplaceSecretInTx(tx, &model.MarketplaceSecret{ListingID: listing.ID, SellerID: user, CodeHash: fmt.Sprintf("fire:%d:%d", fire.ID, listing.ID), CodeEnc: spiritfire.ListingType, Preview: fire.Name, Status: marketplaceSecretAvailable}); err != nil {
		return listing, err
	}
	result := tx.Model(&model.SpiritFire{}).Where("id = ? AND owner_id = ? AND listing_id = 0", fire.ID, user).Update("listing_id", listing.ID)
	if result.Error != nil {
		return listing, result.Error
	}
	if result.RowsAffected != 1 {
		return listing, spiritfire.ErrChanged
	}
	if err := spiritfire.RemoveFromLoadout(tx, user, fire.ID, now); err != nil {
		return listing, err
	}
	return listing, spiritfire.Audit(tx, user, "LIST", fire.ID, fmt.Sprintf("listing=%d price=%d", listing.ID, price))
}
