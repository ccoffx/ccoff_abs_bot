package market

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

const codeCashoutPercent = 60
const MaxCodeCashoutBatchSize = 50

const CodeCashoutEnabledKey = "code_cashout_enabled"

// CheckCodeCashoutEnabled reads persisted state without caching. Call it inside
// the cashout transaction as well so an earlier quote cannot bypass a closure.
func CheckCodeCashoutEnabled(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("CODE_CASHOUT_DB_UNAVAILABLE")
	}
	enabled, err := storage.GetConfigIntFromDBChecked(db, CodeCashoutEnabledKey, 1)
	if err != nil {
		return err
	}
	switch enabled {
	case 0:
		return ErrCodeCashoutDisabled
	case 1:
		return nil
	default:
		return fmt.Errorf("CODE_CASHOUT_CONFIG_INVALID")
	}
}

type CodeCashoutQuote struct {
	Kind     string
	RecordID uint
	Hash     string
	Preview  string
	Name     string
	Points   int
}

// CodeCashoutItemError identifies the 1-based position of a card in a batch.
type CodeCashoutItemError struct {
	Position int
	Err      error
}

func (e *CodeCashoutItemError) Error() string {
	return fmt.Sprintf("code cashout item %d: %v", e.Position, e.Err)
}

func (e *CodeCashoutItemError) Unwrap() error { return e.Err }

func InspectCodeCashout(rawCode string, userID int64) (CodeCashoutQuote, error) {
	quotes, err := InspectCodeCashoutBatch([]string{rawCode}, userID)
	if err != nil {
		return CodeCashoutQuote{}, err
	}
	return quotes[0], nil
}

func InspectCodeCashoutBatch(rawCodes []string, userID int64) ([]CodeCashoutQuote, error) {
	if len(rawCodes) == 0 || len(rawCodes) > MaxCodeCashoutBatchSize {
		return nil, ErrCodeCashoutInvalid
	}
	quotes := make([]CodeCashoutQuote, 0, len(rawCodes))
	seen := make(map[string]struct{}, len(rawCodes))
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := CheckCodeCashoutEnabled(tx); err != nil {
			return err
		}
		for i, raw := range rawCodes {
			raw = strings.TrimSpace(raw)
			hash := security.HashSensitiveToken(raw)
			if hash == "" {
				return storage.ErrSecurityPepperNotConfigured
			}
			if _, exists := seen[hash]; exists {
				return &CodeCashoutItemError{Position: i + 1, Err: ErrCodeCashoutDuplicate}
			}
			quote, err := inspectCodeCashoutInTx(tx, hash, userID)
			if err != nil {
				return cashoutItemError(len(rawCodes), i, err)
			}
			if quote.Preview == "" {
				quote.Preview = security.MaskSecret(raw)
			}
			seen[hash] = struct{}{}
			quotes = append(quotes, quote)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return quotes, nil
}

func cashoutItemError(count, index int, err error) error {
	if count == 1 {
		return err
	}
	return &CodeCashoutItemError{Position: index + 1, Err: err}
}

func inspectCodeCashoutInTx(tx *gorm.DB, codeHash string, userID int64) (CodeCashoutQuote, error) {
	var invite model.InviteCode
	if err := tx.Where("code_hash = ? AND is_used = ? AND cashed_out_at IS NULL", codeHash, false).First(&invite).Error; err == nil {
		if err := storage.CheckCodeOwnership(invite.Source, invite.OwnerUserID, userID); err != nil {
			return CodeCashoutQuote{}, err
		}
		points, err := codeCashoutPointsInTx(tx, "invite", 0)
		if err != nil {
			return CodeCashoutQuote{}, err
		}
		return CodeCashoutQuote{
			Kind:     "invite",
			RecordID: invite.ID,
			Hash:     codeHash,
			Preview:  invite.CodePreview,
			Name:     "邀请码",
			Points:   points,
		}, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return CodeCashoutQuote{}, err
	}

	var renew model.RenewCode
	if err := tx.Where("code_hash = ? AND is_used = ? AND cashed_out_at IS NULL", codeHash, false).First(&renew).Error; err == nil {
		if err := storage.CheckCodeOwnership(renew.Source, renew.OwnerUserID, userID); err != nil {
			return CodeCashoutQuote{}, err
		}
		points, err := codeCashoutPointsInTx(tx, "renew", renew.Days)
		if err != nil {
			return CodeCashoutQuote{}, err
		}
		return CodeCashoutQuote{
			Kind:     "renew",
			RecordID: renew.ID,
			Hash:     codeHash,
			Preview:  renew.CodePreview,
			Name:     fmt.Sprintf("%d 天续期卡", renew.Days),
			Points:   points,
		}, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return CodeCashoutQuote{}, err
	}
	return CodeCashoutQuote{}, ErrCodeCashoutInvalid
}

func codeCashoutPointsInTx(tx *gorm.DB, kind string, days int) (int, error) {
	secret := marketplaceSecretClassification{RenewDays: days}
	switch kind {
	case "invite":
		secret.Source = marketplaceSecretSourceBotInvite
	case "renew":
		if days < 1 || days > 365 {
			return 0, ErrCodeCashoutInvalid
		}
		secret.Source = marketplaceSecretSourceBotRenew
	default:
		return 0, ErrCodeCashoutInvalid
	}
	originalValue, err := marketplaceSecretOriginalValueTx(tx, secret)
	if errors.Is(err, errMarketplaceReferencePriceUnavailable) {
		return 0, ErrCodeCashoutPriceInvalid
	}
	if err != nil {
		return 0, err
	}
	points := calculateCodeCashoutPoints(originalValue)
	if originalValue <= 0 || points <= 0 {
		return 0, ErrCodeCashoutPriceInvalid
	}
	return points, nil
}

func calculateCodeCashoutPoints(originalValue int) int {
	if originalValue <= 0 {
		return 0
	}
	return originalValue * codeCashoutPercent / 100
}

func ExecuteCodeCashout(userID int64, quote CodeCashoutQuote) (int, error) {
	return ExecuteCodeCashoutBatch(userID, []CodeCashoutQuote{quote})
}

func ExecuteCodeCashoutBatch(userID int64, quotes []CodeCashoutQuote) (int, error) {
	if userID == 0 || len(quotes) == 0 || len(quotes) > MaxCodeCashoutBatchSize {
		return 0, ErrCodeCashoutInvalid
	}
	for i, quote := range quotes {
		if quote.RecordID == 0 || strings.TrimSpace(quote.Hash) == "" || quote.Points <= 0 {
			return 0, cashoutItemError(len(quotes), i, ErrCodeCashoutInvalid)
		}
	}

	awarded := 0
	err := storage.RetrySQLiteTransaction(storage.DB, func(tx *gorm.DB) error {
		if err := CheckCodeCashoutEnabled(tx); err != nil {
			return err
		}
		var attemptAwarded int
		for i, quote := range quotes {
			if err := executeCodeCashoutInTx(tx, userID, quote); err != nil {
				return cashoutItemError(len(quotes), i, err)
			}
			attemptAwarded += quote.Points
		}
		awarded = attemptAwarded
		return nil
	})
	if err != nil {
		return 0, err
	}
	return awarded, nil
}

func executeCodeCashoutInTx(tx *gorm.DB, userID int64, quote CodeCashoutQuote) error {
	currentPoints := 0
	now := time.Now()
	switch quote.Kind {
	case "invite":
		var invite model.InviteCode
		if err := tx.Where("id = ? AND code_hash = ? AND is_used = ? AND cashed_out_at IS NULL", quote.RecordID, quote.Hash, false).First(&invite).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrCodeCashoutInvalid
			}
			return err
		}
		if err := storage.CheckCodeOwnership(invite.Source, invite.OwnerUserID, userID); err != nil {
			return err
		}
		points, err := codeCashoutPointsInTx(tx, "invite", 0)
		if err != nil {
			return err
		}
		currentPoints = points
		if currentPoints != quote.Points {
			return ErrCodeCashoutPriceChanged
		}
		res := tx.Model(&model.InviteCode{}).
			Where("id = ? AND code_hash = ? AND is_used = ? AND cashed_out_at IS NULL", invite.ID, quote.Hash, false).
			Updates(map[string]interface{}{
				"is_used":          true,
				"used_by_id":       userID,
				"cashed_out_at":    &now,
				"cashed_out_by_id": userID,
				"cashout_points":   currentPoints,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrCodeCashoutInvalid
		}
	case "renew":
		var renew model.RenewCode
		if err := tx.Where("id = ? AND code_hash = ? AND is_used = ? AND cashed_out_at IS NULL", quote.RecordID, quote.Hash, false).First(&renew).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrCodeCashoutInvalid
			}
			return err
		}
		if err := storage.CheckCodeOwnership(renew.Source, renew.OwnerUserID, userID); err != nil {
			return err
		}
		points, err := codeCashoutPointsInTx(tx, "renew", renew.Days)
		if err != nil {
			return err
		}
		currentPoints = points
		if currentPoints != quote.Points {
			return ErrCodeCashoutPriceChanged
		}
		res := tx.Model(&model.RenewCode{}).
			Where("id = ? AND code_hash = ? AND is_used = ? AND cashed_out_at IS NULL", renew.ID, quote.Hash, false).
			Updates(map[string]interface{}{
				"is_used":          true,
				"used_by_id":       userID,
				"cashed_out_at":    &now,
				"cashed_out_by_id": userID,
				"cashout_points":   currentPoints,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrCodeCashoutInvalid
		}
	default:
		return ErrCodeCashoutInvalid
	}

	if err := closeCashedOutMarketplaceUnitsInTx(tx, quote.Hash); err != nil {
		return err
	}
	refID := fmt.Sprintf("%s:%d", quote.Kind, quote.RecordID)
	if err := storage.ApplyPointDeltaInTx(
		tx,
		userID,
		currentPoints,
		"code_cashout",
		fmt.Sprintf("回收本服%s %s", quote.Name, textfmt.FormatPlainValue(quote.Preview)),
		"code_cashout",
		refID,
	); err != nil {
		return err
	}
	if err := storage.WriteAuditLogInTx(
		tx,
		userID,
		"CASHOUT_CODE",
		refID,
		currentPoints,
		fmt.Sprintf("回收本服%s，preview=%s", quote.Name, textfmt.FormatPlainValue(quote.Preview)),
	); err != nil {
		return err
	}
	return nil
}

func closeCashedOutMarketplaceUnitsInTx(tx *gorm.DB, codeHash string) error {
	var units []model.MarketplaceSecret
	if err := tx.Select("id", "listing_id").
		Where("code_hash = ? AND status = ?", codeHash, marketplaceSecretAvailable).
		Find(&units).Error; err != nil {
		return err
	}
	if len(units) == 0 {
		return nil
	}

	listingIDs := make(map[uint]struct{}, len(units))
	for _, unit := range units {
		res := tx.Model(&model.MarketplaceSecret{}).
			Where("id = ? AND code_hash = ? AND status = ?", unit.ID, codeHash, marketplaceSecretAvailable).
			Update("status", marketplaceSecretClosed)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrCodeCashoutInvalid
		}
		listingIDs[unit.ListingID] = struct{}{}
	}
	for listingID := range listingIDs {
		var remaining int64
		if err := tx.Model(&model.MarketplaceSecret{}).
			Where("listing_id = ? AND status = ?", listingID, marketplaceSecretAvailable).
			Count(&remaining).Error; err != nil {
			return err
		}
		if remaining == 0 {
			if err := tx.Model(&model.MarketplaceListing{}).
				Where("id = ? AND status = ?", listingID, marketplaceStatusActive).
				Update("status", marketplaceStatusClosed).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
