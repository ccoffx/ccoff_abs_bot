package app

import (
	"errors"
	"fmt"
	"log"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/lifecycle"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func claimAccountLifecycle(id uint, now time.Time) (model.User, string, error) {
	var u model.User
	kind := ""
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		// Acquire SQLite's writer lock before reading eligibility. A renewal
		// either commits before this read or is rejected by the durable guard.
		if err := tx.Exec("UPDATE users SET id = id WHERE id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.First(&u, id).Error; err != nil {
			return err
		}
		if storage.IsSuperAdminUser(u) {
			// Configuration may have granted immunity since an earlier failed run.
			return tx.Delete(&model.AccountLifecycleClaim{}, "user_row_id = ? AND kind IN ?", id, []string{"suspend", "delete"}).Error
		}
		var pending model.AccountLifecycleClaim
		err := tx.First(&pending, "user_row_id = ?", id).Error
		if err == nil {
			if (pending.Kind == "suspend" || pending.Kind == "delete") && pending.NextRetryAt != nil && pending.NextRetryAt.After(now) {
				return fmt.Errorf("%s deferred until %s", pending.Kind, pending.NextRetryAt.Format(time.RFC3339))
			}
			kind = pending.Kind
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if u.IsWhitelist || u.AbsUserID == "" || u.ExpireAt == nil {
			return nil
		}
		if u.ExpireAt.After(now) {
			return nil
		}
		if !u.IsSuspended {
			kind = "suspend"
		} else if !u.ExpireAt.AddDate(0, 0, config.AppConfig.AccountGraceDays).After(now) {
			kind = "delete"
		}
		if kind == "" {
			return nil
		}
		return tx.Create(&model.AccountLifecycleClaim{UserRowID: id, Kind: kind, CreatedAt: now}).Error
	})
	return u, kind, err
}

// A successful claim installs the durable database guard before releasing
// the short-lived reservation shared with trial settlement and abuse checks.
func claimScheduledLifecycle(snapshot model.User, now time.Time) (model.User, string, error) {
	release, err := lifecycle.ReserveScheduledAccount(snapshot.TelegramID)
	if err != nil {
		return model.User{}, "", err
	}
	defer release()
	return claimAccountLifecycle(snapshot.ID, now)
}

func runAccountLifecycleAt(bot *tgbotapi.BotAPI, now time.Time) error {
	var users []model.User
	// SQLite dates include offsets. Compare instants, then recheck under the writer lock.
	cutoff := now.Add(time.Duration(config.AppConfig.NotifyBeforeDays) * 24 * time.Hour)
	if err := storage.DB.Select("id", "telegram_id").Where(`
 EXISTS (SELECT 1 FROM account_lifecycle_claims WHERE user_row_id = users.id)
 OR (abs_user_id <> '' AND COALESCE(is_whitelist, 0) = 0 AND expire_at IS NOT NULL AND
 ((julianday(expire_at) <= julianday(?) AND (COALESCE(is_suspended, 0) = 0 OR julianday(expire_at) <= julianday(?)))
 OR (julianday(expire_at) > julianday(?) AND julianday(expire_at) <= julianday(?)
 AND NOT EXISTS (SELECT 1 FROM account_lifecycle_notices WHERE user_row_id=users.id AND day=?))))`,
		now, now.AddDate(0, 0, -config.AppConfig.AccountGraceDays), now, cutoff, storage.DailyOperationsDateKey(now)).Find(&users).Error; err != nil {
		return err
	}
	var failures []error
	for _, snapshot := range users {
		u, kind, err := claimScheduledLifecycle(snapshot, now)
		if err != nil {
			failures = append(failures, fmt.Errorf("user %d claim: %w", snapshot.TelegramID, err))
			continue
		}
		if kind == "" {
			if storage.IsSuperAdminUser(u) || u.IsWhitelist || u.AbsUserID == "" || u.ExpireAt == nil || !u.ExpireAt.After(now) {
				continue
			}
			days := int(u.ExpireAt.Sub(now).Hours() / 24)
			if days >= config.AppConfig.NotifyBeforeDays {
				continue
			}
			day := storage.DailyOperationsDateKey(now)
			var count int64
			if err := storage.DB.Model(&model.AccountLifecycleNotice{}).Where("user_row_id = ? AND day = ?", u.ID, day).Count(&count).Error; err != nil {
				failures = append(failures, err)
				continue
			}
			if count > 0 {
				continue
			}
			if err := sendExpiryNotice(bot, u, model.AccountLifecycleNotice{UserRowID: u.ID, Day: day}, now); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if kind == lifecycle.ListeningAbuseReleaseOperation || kind == "admin_suspend" || kind == "admin_resume" {
			// Each specialized dispatcher resumes its own durable intent.
			continue
		}
		if kind == "reactivate" {
			if err := account.ReactivateExpiredAccount(u.TelegramID); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if kind == "delete" {
			var claim model.AccountLifecycleClaim
			if err := storage.DB.First(&claim, "user_row_id = ? AND kind = ?", u.ID, "delete").Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					failures = append(failures, err)
				}
				continue
			}
			if err := completeAccountDeletion(u, claim); err != nil {
				failures = append(failures, deferLifecycleFailure(u, kind, now, err))
				continue
			}
			message := "🗑 **账户已注销**\n\n账号已超过数据保留期限，账户及听书进度已永久删除。"
			if claim.AuditAction != "" {
				message = "🗑 **账户已注销**\n\n此前确认的账号删除已完成。"
			}
			telegram.ReplyText(bot, u.TelegramID, message)
			continue
		}
		if abs.DefaultClient == nil {
			failures = append(failures, fmt.Errorf("ABS client unavailable"))
			continue
		}
		switch kind {
		case "suspend":
			err = abs.DefaultClient.SetUserActiveStatus(u.AbsUserID, false)
		default:
			err = fmt.Errorf("unknown lifecycle operation %q", kind)
		}
		if err != nil {
			failures = append(failures, deferLifecycleFailure(u, kind, now, err))
			continue
		}
		err = storage.DB.Transaction(func(tx *gorm.DB) error {
			// Removing the guard and finalizing local state are one commit. If
			// audit/cleanup fails the claim remains for restart-safe ABS retries.
			if err := tx.Delete(&model.AccountLifecycleClaim{}, "user_row_id = ? AND kind = ?", u.ID, kind).Error; err != nil {
				return err
			}
			return applySuspendLocalStatusWithAuditDB(tx, 0, u.TelegramID, u.AbsUserID, true, "AUTO_SUSPEND_EXPIRED_USER", "expired lifecycle suspend")
		})
		if err != nil {
			failures = append(failures, deferLifecycleFailure(u, kind, now, err))
			continue
		}
		telegram.ReplyText(bot, u.TelegramID, fmt.Sprintf("⛔ **账号已暂停使用**\n\n账号已到期，请使用续期卡恢复权限。数据保留 `%d` 天，宽限期结束后将永久删除。", config.AppConfig.AccountGraceDays))
	}
	return errors.Join(failures...)
}

func sendExpiryNotice(bot *tgbotapi.BotAPI, u model.User, notice model.AccountLifecycleNotice, now time.Time) error {
	expiresAt := u.ExpireAt.In(storage.DailyOperationsLocation).Format("2006-01-02 15:04:05")
	notice.Attempts++
	notice.NextRetryAt = nil
	if err := telegram.ReplyTextChecked(bot, u.TelegramID, fmt.Sprintf("⚠️ **账号到期预警**\n\n您的听书账号将于 `%s`（北京时间）到期，请及时续期。", expiresAt)); err != nil {
		notice.Forbidden = telegram.IsForbidden(err)
		if !notice.Forbidden {
			next := now.Add(time.Minute << min(6, notice.Attempts-1))
			notice.NextRetryAt = &next
		}
		log.Printf("到期预警失败 user=%d forbidden=%t attempt=%d", u.TelegramID, notice.Forbidden, notice.Attempts)
	}
	return storage.DB.Clauses(clause.OnConflict{UpdateAll: true}).Create(&notice).Error
}

// Runs in the same scheduler lane as the initial scan. Never replay ABS changes for a failed DM.
func retryExpiryNotices(bot *tgbotapi.BotAPI, now time.Time) error {
	var notices []model.AccountLifecycleNotice
	if err := storage.DB.Where("day=? AND next_retry_at <= ?", storage.DailyOperationsDateKey(now), now).Order("next_retry_at,user_row_id").Limit(20).Find(&notices).Error; err != nil {
		return err
	}
	var failures []error
	for _, n := range notices {
		var u model.User
		err := storage.DB.First(&u, n.UserRowID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			failures = append(failures, err)
			continue
		}
		if err != nil || u.IsWhitelist || storage.IsSuperAdminUser(u) || u.AbsUserID == "" || u.ExpireAt == nil || !u.ExpireAt.After(now) || u.ExpireAt.Sub(now) >= time.Duration(config.AppConfig.NotifyBeforeDays)*24*time.Hour {
			err = storage.DB.Model(&n).Update("next_retry_at", nil).Error
		} else {
			err = sendExpiryNotice(bot, u, n, now)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Allow one immediate recovery attempt. Persist backoff for repeated failures
// without delaying any other account or losing the durable mutation guard.
func deferLifecycleFailure(u model.User, kind string, now time.Time, cause error) error {
	failure := fmt.Errorf("user %d %s: %w", u.TelegramID, kind, cause)
	if kind != "suspend" && kind != "delete" {
		return failure
	}
	var claim model.AccountLifecycleClaim
	if err := storage.DB.First(&claim, "user_row_id=? AND kind=?", u.ID, kind).Error; err != nil {
		return errors.Join(failure, err)
	}
	next := now
	if claim.RetryAttempts > 0 {
		next = now.Add(adminStatusRetryDelay(claim.RetryAttempts - 1))
	}
	err := storage.DB.Model(&model.AccountLifecycleClaim{}).Where("user_row_id=? AND kind=? AND created_at=?", u.ID, kind, claim.CreatedAt).Updates(map[string]any{
		"last_attempt_at": now, "next_retry_at": next, "retry_attempts": claim.RetryAttempts + 1,
	}).Error
	return errors.Join(failure, err)
}
