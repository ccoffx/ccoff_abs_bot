package market

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func createMarketplaceSecretListing(sellerID int64, sellerName string, name string, price int, secrets []string) (uint, error) {
	name = strings.TrimSpace(name)
	normalizedSecrets, ok := normalizeMarketplaceSecrets(secrets)
	if sellerID == 0 || !validMarketplaceSecretListingName(name) || price < marketplaceMinUnitPrice || price > marketplaceMaxPrice || !ok {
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
		if err := ensureMarketplaceSecretListingRealmTx(tx, sellerID); err != nil {
			return err
		}

		classifiedSecrets := make([]marketplaceSecretClassification, 0, len(normalizedSecrets))
		for _, raw := range normalizedSecrets {
			codeHash := security.HashSensitiveToken(raw)
			if codeHash == "" {
				return storage.ErrSecurityPepperNotConfigured
			}
			classified, err := classifyMarketplaceSecretTx(tx, codeHash, sellerID)
			if err != nil {
				return err
			}
			classifiedSecrets = append(classifiedSecrets, classified)
		}
		pricing, err := marketplaceSecretPricingTx(tx, classifiedSecrets)
		if err != nil {
			return err
		}
		if err := pricing.validate(price); err != nil {
			return err
		}
		secretSource, err := marketplaceSecretListingSource(classifiedSecrets)
		if err != nil {
			return err
		}
		codeHashes := make([]string, 0, len(classifiedSecrets))
		for _, classified := range classifiedSecrets {
			codeHashes = append(codeHashes, classified.CodeHash)
		}
		var duplicateCount int64
		if err := tx.Model(&model.MarketplaceSecret{}).
			Where("code_hash IN ? AND status = ?", codeHashes, marketplaceSecretAvailable).
			Count(&duplicateCount).Error; err != nil {
			return err
		}
		if duplicateCount > 0 {
			return storage.ErrMarketplaceDuplicateSecret
		}

		listing := model.MarketplaceListing{
			SellerID:     sellerID,
			SellerName:   marketplaceStoredSellerName(sellerName),
			Name:         name,
			ListingType:  marketplaceTypeSecret,
			SecretSource: secretSource,
			Price:        price,
			Status:       marketplaceStatusActive,
			ExpiresAt:    marketplaceListingExpiresAtPtr(time.Now()),
		}
		if err := createMarketplaceListingInTx(tx, &listing); err != nil {
			return err
		}
		txListingID = listing.ID

		for i, raw := range normalizedSecrets {
			codeEnc, err := encryptMarketplaceSecret(raw)
			if err != nil {
				return err
			}
			if err := createMarketplaceSecretInTx(tx, &model.MarketplaceSecret{
				ListingID:   listing.ID,
				SellerID:    sellerID,
				CodeHash:    classifiedSecrets[i].CodeHash,
				CodeEnc:     codeEnc,
				Preview:     security.MaskSecret(raw),
				TokenSource: classifiedSecrets[i].Source,
				TokenRefID:  classifiedSecrets[i].RefID,
				Status:      marketplaceSecretAvailable,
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

func normalizeMarketplaceSecrets(secrets []string) ([]string, bool) {
	if len(secrets) == 0 {
		return nil, false
	}
	normalized := make([]string, 0, len(secrets))
	seen := make(map[string]bool, len(secrets))
	for _, raw := range secrets {
		code := strings.TrimSpace(raw)
		if !validMarketplaceSecretCode(code) {
			return nil, false
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		normalized = append(normalized, code)
	}
	if len(normalized) == 0 {
		return nil, false
	}
	if len(normalized) > marketplaceMaxSecretsPerPost {
		return nil, false
	}
	return normalized, true
}

type marketplaceSecretClassification struct {
	CodeHash    string
	Source      string
	RefID       uint
	RenewDays   int
	RenewSource string
	OwnerUserID int64
}

func classifyMarketplaceSecretTx(tx *gorm.DB, codeHash string, sellerID int64) (marketplaceSecretClassification, error) {
	if codeHash == "" {
		return marketplaceSecretClassification{}, storage.ErrSecurityPepperNotConfigured
	}

	var invite model.InviteCode
	if err := tx.Select("id", "is_used", "source", "owner_user_id").
		Where("code_hash = ?", codeHash).
		First(&invite).Error; err == nil {
		if invite.IsUsed {
			return marketplaceSecretClassification{}, storage.ErrMarketplaceVerifiedInvalid
		}
		if err := storage.CheckCodeOwnership(invite.Source, invite.OwnerUserID, sellerID); err != nil {
			return marketplaceSecretClassification{}, storage.ErrMarketplaceSecretOwnerMismatch
		}
		return marketplaceSecretClassification{CodeHash: codeHash, Source: marketplaceSecretSourceBotInvite, RefID: invite.ID}, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return marketplaceSecretClassification{}, err
	}

	var renew model.RenewCode
	if err := tx.Select("id", "is_used", "days", "source", "owner_user_id").
		Where("code_hash = ?", codeHash).
		First(&renew).Error; err == nil {
		if renew.IsUsed || renew.Days < 1 || renew.Days > 365 {
			return marketplaceSecretClassification{}, storage.ErrMarketplaceVerifiedInvalid
		}
		if err := storage.CheckCodeOwnership(renew.Source, renew.OwnerUserID, sellerID); err != nil {
			return marketplaceSecretClassification{}, storage.ErrMarketplaceSecretOwnerMismatch
		}
		return marketplaceSecretClassification{
			CodeHash:    codeHash,
			Source:      marketplaceSecretSourceBotRenew,
			RefID:       renew.ID,
			RenewDays:   renew.Days,
			RenewSource: renew.Source,
			OwnerUserID: renew.OwnerUserID,
		}, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return marketplaceSecretClassification{}, err
	}

	return marketplaceSecretClassification{}, storage.ErrMarketplaceUnverifiedSecret
}

func marketplaceSecretOriginalValueTx(tx *gorm.DB, secret marketplaceSecretClassification) (int, error) {
	var key string
	var defaultPrice, days int
	switch secret.Source {
	case marketplaceSecretSourceBotInvite:
		key, defaultPrice, days = "invite_price", 300, 30
	case marketplaceSecretSourceBotRenew:
		if secret.RenewDays < 1 || secret.RenewDays > 365 {
			return 0, storage.ErrMarketplaceVerifiedInvalid
		}
		key, defaultPrice, days = "renew_price", 150, secret.RenewDays
	default:
		return 0, storage.ErrMarketplaceUnverifiedSecret
	}
	price, err := storage.GetConfigIntFromDBChecked(tx, key, defaultPrice)
	if err != nil {
		return 0, err
	}
	if price <= 0 || price > marketplaceMaxPrice {
		return 0, errMarketplaceReferencePriceUnavailable
	}
	return (price*days + 29) / 30, nil
}

func marketplaceMinOriginalValuePrice(originalValue int) int {
	if originalValue <= 0 {
		return 0
	}
	return (originalValue*marketplaceMinOriginalValuePercent + 99) / 100
}

func marketplaceMaxOriginalValuePrice(originalValue int) int {
	if originalValue <= 0 {
		return 0
	}
	return originalValue * marketplaceMaxOriginalValuePercent / 100
}

func marketplaceSecretListingSource(secrets []marketplaceSecretClassification) (string, error) {
	if len(secrets) == 0 {
		return "", storage.ErrInvalidMarketplaceListing
	}
	source := marketplaceSecretSource(secrets[0].Source)
	if source == marketplaceSecretSourceThirdParty {
		return "", storage.ErrMarketplaceUnverifiedSecret
	}
	for _, secret := range secrets[1:] {
		if marketplaceSecretSource(secret.Source) != source {
			return "", storage.ErrMarketplaceMixedSecretSource
		}
	}
	return source, nil
}

func marketplaceSecretSource(source string) string {
	switch source {
	case marketplaceSecretSourceBotInvite, marketplaceSecretSourceBotRenew:
		return source
	default:
		return marketplaceSecretSourceThirdParty
	}
}

func marketplaceSecretVerificationLine(listingType string, source string) string {
	if listingType != marketplaceTypeSecret && listingType != "" {
		return ""
	}
	label := marketplaceSecretVerificationText(source)
	if label == "" {
		return ""
	}
	return "卡密来源：" + textfmt.EscapeMarkdown(label) + "\n"
}

func marketplaceSecretVerificationText(source string) string {
	switch marketplaceSecretSource(source) {
	case marketplaceSecretSourceBotInvite:
		return "系统已校验 · 邀请码"
	case marketplaceSecretSourceBotRenew:
		return "系统已校验 · 续期卡"
	default:
		return "三方卡密 · 未校验"
	}
}

func validMarketplaceSecretCode(code string) bool {
	code = strings.TrimSpace(code)
	if code == "" || len([]rune(code)) > marketplaceMaxSecretLen {
		return false
	}
	return !textfmt.ContainsDisallowedControl(code, false)
}

func canCreateMarketplaceSecretListing(userID int64) (bool, string, error) {
	var cul model.Cultivation
	err := storage.DB.Where("user_id = ?", userID).First(&cul).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		cul = model.Cultivation{UserID: userID, MajorRealm: 0, MinorRealm: 1}
		return false, game.GetRealmName(&cul), nil
	}
	if err != nil {
		return false, "", err
	}
	return meetsMarketplaceSecretListingRealm(cul.MajorRealm), game.GetRealmName(&cul), nil
}

func meetsMarketplaceSecretListingRealm(majorRealm int) bool {
	return majorRealm >= marketplaceSecretListingMinMajorRealm
}

func ensureMarketplaceSecretListingRealmTx(tx *gorm.DB, sellerID int64) error {
	var cul model.Cultivation
	err := tx.Select("user_id", "major_realm", "minor_realm").
		Where("user_id = ?", sellerID).
		First(&cul).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return storage.ErrMarketplaceRealmTooLow
	}
	if err != nil {
		return err
	}
	if !meetsMarketplaceSecretListingRealm(cul.MajorRealm) {
		return storage.ErrMarketplaceRealmTooLow
	}
	return nil
}

func createMarketplaceListingInTx(tx *gorm.DB, listing *model.MarketplaceListing) error {
	if tx == nil || listing == nil {
		return fmt.Errorf("MARKETPLACE_LISTING_INVALID")
	}
	entry := *listing
	entry.SellerName = marketplaceDisplayText(entry.SellerName, marketplaceDisplayNameMaxLen, "-")
	entry.Name = marketplaceDisplayText(entry.Name, marketplaceMaxNameLen, "-")
	entry.Description = textfmt.FormatPlainValue(entry.Description)
	entry.ListingType = textfmt.FormatPlainValue(entry.ListingType)
	entry.SecretSource = textfmt.FormatPlainValue(entry.SecretSource)
	entry.ItemName = marketplaceDisplayText(entry.ItemName, marketplaceMaxNameLen, "")
	entry.Status = textfmt.FormatPlainValue(entry.Status)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("MARKETPLACE_LISTING_CREATE_MISSED")
	}
	*listing = entry
	return nil
}

func createMarketplaceSecretInTx(tx *gorm.DB, secret *model.MarketplaceSecret) error {
	if tx == nil || secret == nil {
		return fmt.Errorf("MARKETPLACE_SECRET_INVALID")
	}
	entry := *secret
	entry.Preview = textfmt.FormatPlainValue(entry.Preview)
	entry.TokenSource = textfmt.FormatPlainValue(entry.TokenSource)
	entry.Status = textfmt.FormatPlainValue(entry.Status)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("MARKETPLACE_SECRET_CREATE_MISSED")
	}
	*secret = entry
	return nil
}

func createMarketplaceDisputeInTx(tx *gorm.DB, dispute *model.MarketplaceDispute) error {
	if tx == nil || dispute == nil {
		return fmt.Errorf("MARKETPLACE_DISPUTE_INVALID")
	}
	entry := *dispute
	entry.Reason = textfmt.FormatPlainValue(entry.Reason)
	entry.Status = textfmt.FormatPlainValue(entry.Status)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("MARKETPLACE_DISPUTE_CREATE_MISSED")
	}
	*dispute = entry
	return nil
}

func validMarketplaceSecretListingName(name string) bool {
	name = strings.TrimSpace(name)
	nameLen := len([]rune(name))
	if nameLen < marketplaceMinSecretListingNameLen || nameLen > marketplaceMaxNameLen {
		return false
	}
	return !textfmt.ContainsDisallowedControl(name, false)
}

func validMarketplaceInventoryItemName(name string) bool {
	name = strings.TrimSpace(name)
	nameLen := len([]rune(name))
	if nameLen == 0 || nameLen > marketplaceMaxNameLen {
		return false
	}
	// 至宝是突破高境的专属材料，可由秘境信物兑换或世界 Boss 掉落，严禁上架交易行变现。
	if game.IsCultivationTreasureItemName(name) {
		return false
	}
	return !textfmt.ContainsDisallowedControl(name, false)
}

func marketplaceInventoryOriginalValue(itemName string) (int, bool) {
	itemName = strings.TrimSpace(itemName)
	if itemName == "" {
		return 0, false
	}
	for _, item := range game.TreasureShopItems {
		if item.Name == itemName && item.Price > 0 {
			return item.Price, true
		}
	}
	for _, cfg := range game.GardenSeeds {
		if cfg.SeedName == itemName && cfg.Price > 0 {
			return cfg.Price, true
		}
		if cfg.HerbName == itemName {
			if price := game.GardenHerbBaseSellPrice(cfg); price > 0 {
				return price, true
			}
		}
	}
	for _, recipe := range game.GardenRecipes {
		if recipe.ProductName == itemName {
			if price, ok := marketplaceRecipeOriginalValue(recipe); ok && price > 0 {
				return price, true
			}
		}
	}
	return 0, false
}

func marketplaceRecipeOriginalValue(recipe game.GardenRecipeConfig) (int, bool) {
	total := recipe.AlchemyCost
	for _, material := range recipe.Materials {
		unitPrice, ok := marketplaceInventoryOriginalValue(material.ItemName)
		if !ok || unitPrice <= 0 || material.Quantity <= 0 {
			return 0, false
		}
		total += unitPrice * material.Quantity
	}
	return total, true
}
