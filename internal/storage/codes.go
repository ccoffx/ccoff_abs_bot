package storage

import (
	"encoding/json"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
)

const (
	RenewCodeSourcePointExchange = "point_exchange"
	CodeSourceMarketplace        = "marketplace"
)

const (
	marketplaceCardEligible   = `deleted_at IS NULL AND cashed_out_at IS NULL AND code_hash <> ''`
	marketplaceCardAvailable  = marketplaceCardEligible + ` AND is_used = 0`
	marketplaceInviteReserved = marketplaceCardEligible + ` AND is_used = 1 AND registration_reserved = 1`
	marketplaceCardPrefix     = `CASE
		WHEN length(code_preview) = 8 AND substr(code_preview, 3, 4) = '****' THEN substr(code_preview, 1, 2)
		WHEN length(code_preview) = 12 AND substr(code_preview, 5, 4) = '****' THEN substr(code_preview, 1, 4)
		ELSE ''
	END`
	inviteMarketplaceCardPrefixIndex         = "idx_invite_codes_marketplace_card_prefix"
	reservedInviteMarketplaceCardPrefixIndex = "idx_invite_codes_reserved_marketplace_card_prefix"
	renewMarketplaceCardPrefixIndex          = "idx_renew_codes_marketplace_card_prefix"
)

type MarketplaceCardPreviewMatch struct {
	CodeHash    string
	CodePreview string
	Prefix      string
}

func LookupMarketplaceCardPreviews(db *gorm.DB, fragments []string) ([]MarketplaceCardPreviewMatch, error) {
	encoded, err := json.Marshal(fragments)
	if err != nil {
		return nil, err
	}
	// The empty prefix retains short cards and legacy cards without a usable mask.
	// Keep message fragments out of interpolated SQL logs.
	var rows []MarketplaceCardPreviewMatch
	err = db.Session(&gorm.Session{Logger: logger.Discard}).Raw(`
		WITH fragments AS (SELECT value FROM json_each(?)),
		prefixes AS (SELECT value FROM fragments UNION ALL SELECT ''),
		cards AS (
			SELECT code_hash, code_preview, `+marketplaceCardPrefix+` AS prefix
			FROM invite_codes INDEXED BY `+inviteMarketplaceCardPrefixIndex+`
			WHERE `+marketplaceCardAvailable+` AND (`+marketplaceCardPrefix+`) IN (SELECT value FROM prefixes)
			UNION ALL
			SELECT code_hash, code_preview, `+marketplaceCardPrefix+` AS prefix
			FROM invite_codes INDEXED BY `+reservedInviteMarketplaceCardPrefixIndex+`
			WHERE `+marketplaceInviteReserved+` AND (`+marketplaceCardPrefix+`) IN (SELECT value FROM prefixes)
			UNION ALL
			SELECT code_hash, code_preview, `+marketplaceCardPrefix+` AS prefix
			FROM renew_codes INDEXED BY `+renewMarketplaceCardPrefixIndex+`
			WHERE `+marketplaceCardAvailable+` AND (`+marketplaceCardPrefix+`) IN (SELECT value FROM prefixes)
		)
		SELECT code_hash, code_preview, prefix FROM cards
		WHERE prefix = '' OR substr(code_preview, -length(prefix)) IN (SELECT value FROM fragments)`, string(encoded)).Scan(&rows).Error
	return rows, err
}

func HasMarketplaceCardAtRisk(db *gorm.DB, hashes []string) (bool, error) {
	if len(hashes) == 0 {
		return false, nil
	}
	var found bool
	err := db.Raw(`SELECT EXISTS (
		SELECT 1 FROM invite_codes WHERE `+marketplaceCardEligible+`
			AND (is_used = 0 OR (is_used = 1 AND registration_reserved = 1)) AND code_hash IN ?
		UNION ALL
		SELECT 1 FROM renew_codes WHERE `+marketplaceCardAvailable+` AND code_hash IN ?
	)`, hashes, hashes).Scan(&found).Error
	return found, err
}

func MigrateLegacyInviteRegistrationReservations(db *gorm.DB) error {
	const marker = "migration_invite_registration_reservations_v1"
	return db.Transaction(func(tx *gorm.DB) error {
		done, err := GetConfigIntFromDBChecked(tx, marker, 0)
		if err != nil || done != 0 {
			return err
		}
		// Before the reservation flag existed, the last registration audit
		// event distinguished an outstanding reservation from a spent invite.
		if err := tx.Exec(`
			WITH latest_outcomes AS (
				SELECT MAX(id) AS id FROM audit_logs
				WHERE action IN ('RESERVE_INVITE_CODE', 'RELEASE_INVITE_CODE', 'USE_INVITE_CODE')
				AND target GLOB 'invite_code_id=[0-9]*'
				GROUP BY target
			)
			UPDATE invite_codes SET registration_reserved = 1
			FROM latest_outcomes JOIN audit_logs AS outcome ON outcome.id = latest_outcomes.id
			WHERE invite_codes.id = CAST(substr(outcome.target, length('invite_code_id=') + 1) AS INTEGER)
			AND outcome.target = 'invite_code_id=' || invite_codes.id
			AND outcome.action = 'RESERVE_INVITE_CODE'
			AND invite_codes.is_used = 1 AND invite_codes.registration_reserved = 0
			AND invite_codes.deleted_at IS NULL AND invite_codes.cashed_out_at IS NULL`).Error; err != nil {
			return err
		}
		return UpsertSystemConfigValueInTx(tx, marker, "1")
	})
}

func CheckCodeOwnership(source string, ownerUserID, userID int64) error {
	if ownerUserID != 0 || source == RenewCodeSourcePointExchange || source == CodeSourceMarketplace {
		if ownerUserID == 0 || ownerUserID != userID {
			return ErrCodeOwnerMismatch
		}
	}
	return nil
}

func CreateRenewCodeRecord(tx *gorm.DB, rawCode string, days int) error {
	return CreateRenewCodeRecordWithMeta(tx, rawCode, days, "", 0)
}

func CreateRenewCodeRecordWithMeta(tx *gorm.DB, rawCode string, days int, source string, ownerUserID int64) error {
	if days < 1 || days > 365 {
		return ErrInvalidRenewCode
	}
	if tx == nil {
		tx = DB
	}

	codeHash := security.HashSensitiveToken(rawCode)
	if codeHash == "" {
		return ErrSecurityPepperNotConfigured
	}

	res := tx.Create(&model.RenewCode{
		CodeHash:    codeHash,
		CodePreview: security.MaskSecret(rawCode),
		Days:        days,
		Source:      strings.TrimSpace(source),
		OwnerUserID: ownerUserID,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("RENEW_CODE_CREATE_MISSED")
	}
	return nil
}

func CreateInviteCodeRecord(tx *gorm.DB, rawCode string) error {
	return CreateInviteCodeRecordWithMeta(tx, rawCode, "", 0)
}

func CreateInviteCodeRecordWithMeta(tx *gorm.DB, rawCode, source string, ownerUserID int64) error {
	if tx == nil {
		tx = DB
	}

	codeHash := security.HashSensitiveToken(rawCode)
	if codeHash == "" {
		return ErrSecurityPepperNotConfigured
	}

	res := tx.Create(&model.InviteCode{
		CodeHash:    codeHash,
		CodePreview: security.MaskSecret(rawCode),
		Source:      strings.TrimSpace(source),
		OwnerUserID: ownerUserID,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("INVITE_CODE_CREATE_MISSED")
	}
	return nil
}
