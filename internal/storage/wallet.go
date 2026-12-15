package storage

import (
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/textfmt"
)

func ApplyPointDeltaInTx(
	tx *gorm.DB,
	userID int64,
	delta int,
	txType string,
	description string,
	refType string,
	refID string,
) error {
	if tx == nil {
		return fmt.Errorf("数据库事务为空")
	}

	if userID == 0 {
		return fmt.Errorf("用户ID为空")
	}

	if delta == 0 {
		return nil
	}

	updateQuery := tx.Model(&model.User{}).Where("telegram_id = ?", userID)

	// 扣积分时加上余额条件，避免扣成负数。
	if delta < 0 {
		if delta == math.MinInt {
			return ErrPointsNotEnough
		}
		updateQuery = updateQuery.Where("points >= ?", -delta)
	} else {
		// SQLite converts overflowing integer sums to floating point.
		updateQuery = updateQuery.Where("points <= ?", math.MaxInt-delta)
	}

	res := updateQuery.UpdateColumn("points", gorm.Expr("points + ?", delta))
	if res.Error != nil {
		return res.Error
	}

	if res.RowsAffected == 0 {
		var exists int64
		if err := tx.Model(&model.User{}).
			Where("telegram_id = ?", userID).
			Count(&exists).Error; err != nil {
			return err
		}

		if exists == 0 {
			return ErrUserNotFound
		}

		if delta < 0 {
			return ErrPointsNotEnough
		}

		return ErrPointOverflow
	}

	var afterUser model.User
	if err := tx.Select("telegram_id", "username", "display_name", "points").
		Where("telegram_id = ?", userID).
		First(&afterUser).Error; err != nil {
		return err
	}

	afterPoints := afterUser.Points
	beforePoints := afterPoints - delta

	txRes := tx.Create(&model.PointTransaction{
		UserID:        userID,
		UserName:      afterUser.DisplayLabel(),
		Type:          txType,
		Delta:         delta,
		BalanceBefore: beforePoints,
		BalanceAfter:  afterPoints,
		Description:   description,
		RefType:       refType,
		RefID:         refID,
	})
	if txRes.Error != nil {
		return txRes.Error
	}
	if txRes.RowsAffected == 0 {
		return fmt.Errorf("POINT_TRANSACTION_CREATE_MISSED")
	}
	return nil
}

func SignInMonthKey(t time.Time) string {
	loc := time.FixedZone("CST", 8*3600)
	return t.In(loc).Format("200601")
}

func SignInDateKey(t time.Time) string {
	loc := time.FixedZone("CST", 8*3600)
	return t.In(loc).Format("2006-01-02")
}

func IsUniqueConstraintError(err error) bool {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	var dbErr sqlite3.Error
	return errors.As(err, &dbErr) &&
		(dbErr.ExtendedCode == sqlite3.ErrConstraintUnique || dbErr.ExtendedCode == sqlite3.ErrConstraintPrimaryKey)
}

func getUserRoleFromDBChecked(db *gorm.DB, userID int64) (string, error) {
	if config.AppConfig != nil && config.AppConfig.AdminIDs != nil && config.AppConfig.AdminIDs[userID] {
		return "super_admin", nil
	}
	if db == nil {
		return "user", fmt.Errorf("ROLE_DB_EMPTY")
	}
	var u model.User
	err := db.Where("telegram_id = ?", userID).First(&u).Error
	if err == nil {
		if strings.TrimSpace(u.Role) == "" {
			return "user", nil
		}
		return u.Role, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "user", nil
	}
	return "user", err
}

func getUserRoleFromDB(db *gorm.DB, userID int64) string {
	role, err := getUserRoleFromDBChecked(db, userID)
	if err != nil {
		log.Printf("⚠️ 用户角色读取失败，按普通用户处理: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}
	return role
}

func GetUserRole(userID int64) string {
	return getUserRoleFromDB(DB, userID)
}

func getAuditActorRoleInTx(tx *gorm.DB, actorID int64) (string, error) {
	if actorID == 0 {
		return "system", nil
	}
	return getUserRoleFromDBChecked(tx, actorID)
}

func IsSuperAdmin(userID int64) bool {
	return GetUserRole(userID) == "super_admin"
}

func CheckedPointSum(balance, delta int) (int, error) {
	if (delta > 0 && balance > math.MaxInt-delta) || (delta < 0 && balance < math.MinInt-delta) {
		return 0, ErrPointOverflow
	}
	return balance + delta, nil
}

func AdminAdjustSingleLimitExceeded(delta int) bool {
	return delta < -5000 || delta > 5000
}

func AbsInt(v int) int {
	if v == math.MinInt {
		return math.MaxInt
	}
	if v < 0 {
		return -v
	}
	return v
}

func AdminAdjustDailyLimitExceeded(todayTotal int, delta int) bool {
	if todayTotal < 0 || todayTotal > 20000 {
		return true
	}
	remaining := 20000 - todayTotal
	return delta < -remaining || delta > remaining
}

func cachedTelegramDisplayName(displayName string, telegramID int64) string {
	displayName = strings.TrimSpace(displayName)
	name := strings.TrimSpace(strings.TrimPrefix(displayName, "@"))
	if model.IsGroupDisplayPlaceholder(name, telegramID) && !model.IsGroupDisplayPlaceholder(displayName, telegramID) {
		// Keep the @ when stripping it would turn a Telegram handle into a placeholder.
		return displayName
	}
	return name
}

func EnsureUserWalletInTx(tx *gorm.DB, tgUser *tgbotapi.User) (model.User, string, error) {
	if tgUser == nil {
		return model.User{}, "", ErrTelegramUserMissing
	}
	return ensureUserWalletInTx(tx, tgUser.ID, textfmt.GetTelegramDisplayName(tgUser), true)
}

// EnsureUserWalletFromSnapshotInTx restores a missing wallet without refreshing a live profile from old activity data.
func EnsureUserWalletFromSnapshotInTx(tx *gorm.DB, userID int64, name string) error {
	_, _, err := ensureUserWalletInTx(tx, userID, name, false)
	return err
}

func ensureUserWalletInTx(tx *gorm.DB, userID int64, displayName string, refreshName bool) (model.User, string, error) {
	var u model.User
	err := tx.Where("telegram_id = ?", userID).First(&u).Error
	if err == nil {
		if refreshName {
			RefreshUserDisplayNameInTx(tx, &u, displayName)
		}
		return u, displayName, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return model.User{}, displayName, err
	}

	u = model.User{
		TelegramID:  userID,
		Username:    model.WalletPlaceholderUsername(userID),
		DisplayName: cachedTelegramDisplayName(displayName, userID),
		Points:      0,
	}
	res := tx.Create(&u)
	if res.Error != nil {
		if IsUniqueConstraintError(res.Error) {
			if retryErr := tx.Where("telegram_id = ?", userID).First(&u).Error; retryErr == nil {
				if refreshName {
					RefreshUserDisplayNameInTx(tx, &u, displayName)
				}
				return u, displayName, nil
			}
		}
		return model.User{}, displayName, res.Error
	}
	if res.RowsAffected == 0 {
		return model.User{}, displayName, fmt.Errorf("USER_WALLET_CREATE_MISSED")
	}

	return u, displayName, nil
}

// RefreshUserDisplayNameInTx 钱包事务内顺带刷新显示名缓存（尽力而为：失败仅记日志，不影响钱包主流程）。
// 对外展示使用缓存的真人称呼，替代 ghost_tg_* 占位用户名。
// 仅在值变化时写入，避免热路径写放大。
func RefreshUserDisplayNameInTx(tx *gorm.DB, u *model.User, displayName string) {
	if tx == nil || u == nil || u.TelegramID == 0 {
		return
	}
	fresh := cachedTelegramDisplayName(displayName, u.TelegramID)
	if fresh == "" || fresh == fmt.Sprint(u.TelegramID) || strings.TrimSpace(u.DisplayName) == fresh {
		return
	}
	query := tx.Model(&model.User{}).Where("telegram_id = ? AND COALESCE(display_name, '') <> ?", u.TelegramID, fresh)
	if u.ID != 0 {
		query = query.Where("id = ?", u.ID)
	}
	if err := query.Update("display_name", fresh).Error; err != nil {
		log.Printf("⚠️ 用户显示名缓存刷新失败: user=%d err=%s", u.TelegramID, textfmt.FormatPlainError(err))
		return
	}
	u.DisplayName = fresh
}

// CacheTelegramDisplayName refreshes an existing profile without creating a wallet.
func CacheTelegramDisplayName(telegramUser *tgbotapi.User) {
	if telegramUser != nil {
		RefreshUserDisplayName(&model.User{TelegramID: telegramUser.ID}, telegramUser)
	}
}

func RefreshUserDisplayName(user *model.User, telegramUser *tgbotapi.User) {
	if user != nil && telegramUser != nil && user.TelegramID == telegramUser.ID {
		RefreshUserDisplayNameInTx(DB, user, textfmt.GetTelegramDisplayName(telegramUser))
	}
}

func EnsureUserWallet(tgUser *tgbotapi.User) (model.User, string, error) {
	var u model.User
	var displayName string
	err := DB.Transaction(func(tx *gorm.DB) error {
		txUser, txDisplayName, innerErr := EnsureUserWalletInTx(tx, tgUser)
		if innerErr != nil {
			return innerErr
		}
		u = txUser
		displayName = txDisplayName
		return nil
	})
	if err != nil {
		return model.User{}, "", err
	}
	return u, displayName, nil
}
