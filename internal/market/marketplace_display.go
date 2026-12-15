package market

import (
	"fmt"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func formatMarketplacePurchaseLine(purchase model.MarketplacePurchase, buyerName, sellerName string, adminView bool) string {
	gross := MarketplacePurchaseGrossAmount(purchase)
	feeAmount := marketplacePurchaseFeeAmount(purchase, gross)
	sellerAmount := MarketplacePurchaseSellerAmount(purchase, gross)
	line := fmt.Sprintf(
		"订单 #%d｜商品 #%d｜%s x%d\n买家：%s｜卖家：%s\n成交：%d｜手续费：%d｜卖家实收：%d｜状态：%s\n",
		purchase.ID,
		purchase.ListingID,
		marketplaceDisplayText(purchase.ItemName, marketplaceDisplayNameMaxLen, "-"),
		purchase.Quantity,
		textfmt.TelegramNameMention(purchase.BuyerID, buyerName, marketplaceDisplayNameMaxLen),
		textfmt.TelegramNameMention(purchase.SellerID, sellerName, marketplaceDisplayNameMaxLen),
		gross,
		feeAmount,
		sellerAmount,
		marketplacePurchaseStatusText(purchase.Status),
	)
	line += fmt.Sprintf("买家 TG ID：%d", purchase.BuyerID)
	if adminView {
		line += fmt.Sprintf("｜卖家 TG ID：%d\n", purchase.SellerID)
		line += fmt.Sprintf("类型：%s｜卡密预览：%s\n",
			marketplaceTypeText(purchase.DeliveryType),
			marketplaceDisplayText(purchase.CodePreview, marketplaceDisplayPreviewMaxLen, "-"),
		)
	} else {
		line += "\n"
		if strings.TrimSpace(purchase.CodePreview) != "" {
			line += fmt.Sprintf("卡密预览：%s\n", marketplaceDisplayText(purchase.CodePreview, marketplaceDisplayPreviewMaxLen, "-"))
		}
	}
	return line + "\n"
}

func marketplaceDisplayText(text string, maxLen int, fallback string) string {
	text = strings.Map(func(r rune) rune {
		if textfmt.ContainsDisallowedControl(string(r), false) {
			return ' '
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return fallback
	}
	return textfmt.TruncateRunes(text, maxLen)
}

func MarketplacePurchaseGrossAmount(purchase model.MarketplacePurchase) int {
	return max(purchase.GrossAmount, 0)
}

func marketplacePurchaseFeeAmount(purchase model.MarketplacePurchase, gross int) int {
	if gross < 0 {
		gross = 0
	}
	if purchase.FeeAmount < 0 {
		return 0
	}
	if purchase.FeeAmount > gross {
		return gross
	}
	return purchase.FeeAmount
}

func MarketplacePurchaseSellerAmount(purchase model.MarketplacePurchase, gross int) int {
	return textfmt.MinInt(max(purchase.SellerAmount, 0), max(gross, 0))
}

func marketplaceVisibleItemName(name string) string {
	return marketplaceDisplayText(name, marketplaceDisplayNameMaxLen, "-")
}

func marketplaceMarkdownItemName(name string) string {
	return textfmt.EscapeMarkdown(marketplaceVisibleItemName(name))
}

func MarketplaceListingTypeForPurchase(listingType string) (string, error) {
	switch listingType {
	case marketplaceTypeSecret:
		return marketplaceTypeSecret, nil
	case spiritfire.ListingType:
		return spiritfire.ListingType, nil
	case marketplaceTypeInventory:
		return marketplaceTypeInventory, nil
	default:
		return "", storage.ErrMarketplaceInvalidType
	}
}

func validateMarketplaceListingAsset(listing model.MarketplaceListing) error {
	if _, err := MarketplaceListingTypeForPurchase(listing.ListingType); err != nil {
		return err
	}
	if listing.ListingType == marketplaceTypeInventory &&
		(!validMarketplaceInventoryItemName(listing.ItemName) || listing.ItemName != strings.TrimSpace(listing.ItemName) || listing.ItemName != listing.Name) {
		return storage.ErrInvalidMarketplaceListing
	}
	return nil
}

func marketplaceInventoryQuantityPrompt(itemName string, quantity int) string {
	return fmt.Sprintf(
		"当前【%s】可上架 `%d` 个。\n\n请发送本次上架数量，范围 1-%d：",
		marketplaceVisibleItemName(itemName),
		quantity,
		textfmt.MinInt(quantity, marketplaceMaxInventoryUnits),
	)
}

func marketplaceStoredSellerName(name string) string {
	return marketplaceDisplayText(name, marketplaceDisplayNameMaxLen, "")
}

func sendPlainTextNoMarkdown(bot *tgbotapi.BotAPI, chatID int64, text string) {
	telegram.SendLongPlainText(bot, chatID, text)
}
