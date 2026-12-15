package app

import (
	"errors"
	"fmt"
	"log"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleDeleteAuth() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "⚠️ 未检测到有效账户。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 注销安全码校验读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	if ok, errMsg := storage.VerifyUserSecurityCodeWithCooldown(userID, text, u.SecurityCode); !ok {
		telegram.ReplyText(bot, chatID, errMsg)
		telegram.ClearSession(userID)
		return
	}

	session.SetStep("WAITING_CONFIRM_DELETE")
	telegram.ReplyText(bot, chatID, "⚠️ **最终确认**：此操作不可逆，将永久删除 ABS 账号和本地档案。\n\n确认请回复：`确认注销`")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleUnbindAuth() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "⚠️ 未检测到有效账户。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 解绑安全码校验读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	if ok, errMsg := storage.VerifyUserSecurityCodeWithCooldown(userID, text, u.SecurityCode); !ok {
		telegram.ReplyText(bot, chatID, errMsg)
		telegram.ClearSession(userID)
		return
	}

	if err := account.UnbindLocalUserWithAudit(userID, u.AbsUserID); err != nil {
		log.Printf("⚠️ 解绑本地档案或审计写入失败: user=%d abs=%s err=%s", userID, textfmt.FormatPlainValue(u.AbsUserID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 解绑失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	telegram.SendUserMainMenu(bot, chatID, "🔄 **本地安全解除挂载成功！**\n\n您的资产档案已冻结保留，重新绑定时不会重新赠送有效期。")
	telegram.ClearSession(userID)
}

func (r privateRequest) handleRenewCode() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if config.AppConfig.NoticeGroupID != 0 && !telegram.IsUserInGroupFresh(bot, userID, config.AppConfig.NoticeGroupID) {
		telegram.ReplyText(bot, chatID, "🚫 检测到您当前不在指定群组内，无法使用续期卡。")
		telegram.ClearSession(userID)
		return
	}

	renewHash := security.HashSensitiveToken(text)
	if renewHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
		telegram.ClearSession(userID)
		return
	}

	result, err := account.RedeemRenewCodeByHash(userID, renewHash)

	if err != nil {
		switch storage.RenewRedeemErrorCode(err) {
		case "INVALID_RENEW_CODE":
			telegram.ReplyText(bot, chatID, "❌ 卡密无效或已被消费。")
		case "USER_NOT_FOUND":
			telegram.ReplyText(bot, chatID, "⚠️ 未检测到有效账户。")
		case "PERMANENT_ACCOUNT_NO_RENEW":
			telegram.ReplyText(bot, chatID, "⚠️ 当前账号永久有效，无需续期。卡密仍未消费。")
		case "TRIAL_CANNOT_USE_RENEW_CODE":
			telegram.ReplyText(bot, chatID, "⚠️ 当前为新人体验账号，仅支持新人体验延期。普通续期卡需使用正式邀请码转正后才能使用。")
		case "CODE_OWNER_MISMATCH":
			telegram.ReplyText(bot, chatID, "⚠️ 这张续期卡已登记归属，仅限当前持有人本人使用；若需转让，请通过交易行出售后完成归属转移。")
		case "SECURITY_PEPPER_NOT_CONFIGURED":
			telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
		default:
			telegram.ReplyText(bot, chatID, "❌ 续期失败，请稍后重试。")
		}
		return
	}

	account.SendRenewRedeemResult(bot, chatID, userID, result)
	telegram.ClearSession(userID)
}

func (r privateRequest) handleConfirmDelete() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text == "确认注销" {
		if storage.IsSuperAdmin(userID) {
			telegram.ReplyText(bot, chatID, "❌ 超级管理员账号禁止通过自助注销物理删除。请先完成权限交接并移出超级管理员名单后再处理。")
			telegram.ClearSession(userID)
			return
		}

		var u model.User
		userErr := storage.DB.Where("telegram_id = ?", userID).First(&u).Error
		if userErr == nil {
			if err := deleteAccountWithAudit(userID, userID, u.AbsUserID, "SELF_DELETE_USER", func(deleted model.User) string {
				return fmt.Sprintf("用户自助注销并物理删除本地档案：username=%s tg=%d abs_user_id=%s", textfmt.FormatPlainValue(deleted.Username), userID, textfmt.FormatPlainValue(deleted.AbsUserID))
			}); err != nil {
				log.Printf("⚠️ 用户自助注销待重试: user=%d abs=%s err=%s", userID, textfmt.FormatPlainValue(u.AbsUserID), textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "⚠️ 注销暂未完成，本地档案已保留。请重试注销或联系管理员；删除处理期间无法续期或换绑。")
				telegram.ClearSession(userID)
				return
			}
			telegram.ReplyText(bot, chatID, "🗑 账户和本地安全档案已连根抹除。")
		} else if errors.Is(userErr, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "⚠️ 未找到本地账户档案，注销无需执行。")
		} else {
			log.Printf("⚠️ 自助注销读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(userErr))
			telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，注销未执行，请稍后重试。")
		}
	} else {
		telegram.ReplyText(bot, chatID, "注销中止。")
	}
	telegram.ClearSession(userID)

}
