package market

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
)

func parseMarketplaceID(text string, prefix string) (uint, bool) {
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), prefix))
	id64, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || id64 == 0 {
		return 0, false
	}
	return uint(id64), true
}

func parseMarketplaceBuyCommand(text string) (uint, int, bool) {
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "购买商品"))
	parts := strings.Fields(raw)
	if len(parts) < 1 || len(parts) > 2 {
		return 0, 0, false
	}
	id64, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil || id64 == 0 {
		return 0, 0, false
	}
	qty := 1
	if len(parts) == 2 {
		qtyText := strings.TrimSpace(parts[1])
		parsed, err := strconv.ParseInt(qtyText, 10, 64)
		if err != nil {
			if isPositiveIntegerText(qtyText) {
				return uint(id64), marketplaceMaxBuyQuantity + 1, true
			}
			return 0, 0, false
		}
		if parsed <= 0 {
			return 0, 0, false
		}
		if parsed > int64(marketplaceMaxBuyQuantity) {
			return uint(id64), marketplaceMaxBuyQuantity + 1, true
		}
		qty = int(parsed)
	}
	return uint(id64), qty, true
}

func isPositiveIntegerText(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func calculateMarketplaceFee(amount int) int {
	if amount <= 0 || marketplaceFeePercent <= 0 {
		return 0
	}
	fee := amount * marketplaceFeePercent / 100
	if fee < 1 {
		fee = 1
	}
	if fee >= amount {
		fee = amount - 1
	}
	if fee < 0 {
		return 0
	}
	return fee
}

func countMarketplaceListingStock(listingID uint) (int64, error) {
	var count int64
	err := storage.DB.Model(&model.MarketplaceSecret{}).
		Where("listing_id = ? AND status = ?", listingID, marketplaceSecretAvailable).
		Count(&count).Error
	return count, err
}

func marketplaceStockText(stock int64, available bool) string {
	if !available {
		return "读取失败"
	}
	return fmt.Sprintf("%d", stock)
}

func displayMarketplaceSeller(listing model.MarketplaceListing) string {
	return storage.GroupNameIn(storage.DB, listing.SellerID, listing.SellerName)
}

func marketplaceStatusText(status string) string {
	switch status {
	case marketplaceStatusActive:
		return "在售"
	case marketplaceStatusClosed:
		return "已下架"
	case marketplaceStatusReview:
		return "异常待核查"
	default:
		return "未知状态"
	}
}

func marketplaceDisputeStatusText(status string) string {
	switch status {
	case marketplaceDisputeOpen:
		return "处理中"
	case marketplaceDisputeClosed:
		return "已关闭"
	default:
		return "未知状态"
	}
}

func marketplacePurchaseStatusText(status string) string {
	switch status {
	case "paid":
		return "已支付"
	default:
		return "未知状态"
	}
}

func marketplaceTypeText(listingType string) string {
	switch listingType {
	case marketplaceTypeSecret:
		return "自由卡密"
	case spiritfire.ListingType:
		return "唯一异火"
	case marketplaceTypeInventory:
		return "背包物品"
	default:
		return "未知类型"
	}
}

func encryptMarketplaceSecret(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("EMPTY_MARKETPLACE_SECRET")
	}

	pepper := security.GetSensitivePepper()
	if pepper == "" {
		return "", storage.ErrSecurityPepperNotConfigured
	}

	key := sha256.Sum256([]byte("marketplace-secret:" + pepper))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}

	sealed := gcm.Seal(nil, nonce, []byte(raw), nil)
	payload := append(nonce, sealed...)
	return "gcm$" + base64.RawURLEncoding.EncodeToString(payload), nil
}

func decryptMarketplaceSecret(encrypted string) (string, error) {
	encrypted = strings.TrimSpace(encrypted)
	if !strings.HasPrefix(encrypted, "gcm$") {
		return "", fmt.Errorf("INVALID_MARKETPLACE_SECRET_CIPHER")
	}

	pepper := security.GetSensitivePepper()
	if pepper == "" {
		return "", storage.ErrSecurityPepperNotConfigured
	}

	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encrypted, "gcm$"))
	if err != nil {
		return "", err
	}

	key := sha256.Sum256([]byte("marketplace-secret:" + pepper))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(payload) <= gcm.NonceSize() {
		return "", fmt.Errorf("INVALID_MARKETPLACE_SECRET_PAYLOAD")
	}

	nonce := payload[:gcm.NonceSize()]
	ciphertext := payload[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
