package app

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleRegUser() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	valid, _ := regexp.MatchString(`^[a-zA-Z0-9_]{3,20}$`, text)
	if !valid {
		telegram.ReplyText(bot, chatID, "❌ 用户名格式不合规！只允许 3-20 位的字母、数字或下划线：")
		return
	}

	session.SetTemp("username", text)

	if session.GetTemp("referral_code") != "" {
		session.SetStep("WAITING_REG_SEC_CODE")
		telegram.ReplyText(bot, chatID, "🛡️ 第二步：请设置安全码(PIN)，至少 6 位。")
		telegram.UserSessions.Store(userID, session)
		return
	}

	// 已由兑换流程预填邀请码时，不再要求重复输入。
	if session.GetTemp("invite_hash") != "" {
		session.SetStep("WAITING_REG_SEC_CODE")
		telegram.ReplyText(bot, chatID, "🛡️ **第二步：请设置安全码(PIN)**")
		telegram.UserSessions.Store(userID, session)
		return
	}

	if config.AppConfig.InviteRequired {
		campaign, available, openErr := activeOpenRegistrationAt(storage.DB, time.Now())
		if openErr != nil {
			log.Printf("⚠️ 注册时读取开放注册状态失败，保守回退邀请码流程: user=%d err=%s", userID, textfmt.FormatPlainError(openErr))
		}
		if openErr == nil && available {
			session.SetTemp("open_registration_campaign_id", campaign.CampaignID)
			session.SetStep("WAITING_REG_SEC_CODE")
			telegram.ReplyText(bot, chatID, "🚪 当前处于开放注册期，无需邀请码。\n\n🛡️ **第二步：请设置安全码(PIN)**")
		} else {
			session.SetTemp("open_registration_campaign_id", "")
			session.SetStep("WAITING_REG_INVITE")
			telegram.ReplyText(bot, chatID, "🎫 **第二步：请输入您的邀请码**")
		}
	} else {
		session.SetStep("WAITING_REG_SEC_CODE")
		telegram.ReplyText(bot, chatID, "🛡️ **第二步：请设置安全码(PIN)**")
	}

	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleRegInvite() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	inviteHash := security.HashSensitiveToken(text)
	if inviteHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
		telegram.ClearSession(userID)
		return
	}

	var invite model.InviteCode
	if err := storage.DB.Where("code_hash = ? AND is_used = ?", inviteHash, false).First(&invite).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("注册邀请码预校验读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 邀请码暂时读取失败，请稍后重试。")
			return
		}
		telegram.ReplyText(bot, chatID, "❌ 邀请码无效，请重新输入或发送 `取消`：")
		return
	}

	if err := storage.CheckCodeOwnership(invite.Source, invite.OwnerUserID, userID); err != nil {
		telegram.ReplyText(bot, chatID, "❌ 该邀请码仅限当前持有人使用；转让请通过交易行。")
		return
	}

	session.SetTemp("invite_hash", inviteHash)
	session.SetTemp("invite_preview", security.MaskSecret(text))
	session.SetStep("WAITING_REG_SEC_CODE")
	telegram.ReplyText(bot, chatID, "🛡️ **第三步：请设置安全码(PIN)**")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleTrialFormalInvite() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	inviteHash := security.HashSensitiveToken(text)
	if inviteHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
		telegram.ClearSession(userID)
		return
	}
	nextExpireAt, err := account.ConvertTrialToFormalWithInviteCode(userID, inviteHash)
	if err != nil {
		if errors.Is(err, storage.ErrCodeOwnerMismatch) {
			telegram.ReplyText(bot, chatID, "❌ 该邀请码仅限当前持有人使用；转让请通过交易行。")
			return
		}
		if errors.Is(err, storage.ErrInvalidInviteCode) {
			telegram.ReplyText(bot, chatID, "❌ 邀请码无效或已被使用，请重新输入或发送 `取消`。")
			return
		}
		if errors.Is(err, storage.ErrTrialFormalInviteOnly) {
			telegram.ReplyText(bot, chatID, "⚠️ 当前账号不是新人体验账号，无需转正。")
			telegram.ClearSession(userID)
			return
		}
		log.Printf("trial formal conversion failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 转正失败，请稍后重试。")
		return
	}
	telegram.ReplyText(bot, chatID, formalAccountConversionText(nextExpireAt))
	telegram.ClearSession(userID)
}

func (r privateRequest) handleRegSecCode() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if len(text) < 6 {
		telegram.ReplyText(bot, chatID, "❌ 安全码过短，请至少设置 6 位：")
		return
	}

	secCodeHash := security.HashSensitiveToken(text)
	if secCodeHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("security_code_hash", secCodeHash)
	session.SetStep("WAITING_REG_PASS")
	telegram.ReplyText(bot, chatID, "🔐 **最后一步：请输入您的 ABS 登录密码**\n\n密码只会用于本次开户，不会写入机器人本地会话。")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleRegPass() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if len(text) < 6 {
		telegram.ReplyText(bot, chatID, "❌ 密码太短，请至少 6 位：")
		return
	}

	username := session.GetTemp("username")
	password := text
	inviteHash := session.GetTemp("invite_hash")
	referralCode := session.GetTemp("referral_code")
	secCodeHash := session.GetTemp("security_code_hash")

	if username == "" || secCodeHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 注册会话已失效，请重新开始注册。")
		telegram.ClearSession(userID)
		return
	}

	var openReservation model.OpenRegistrationReservation
	openCampaignID := session.GetTemp("open_registration_campaign_id")
	if inviteHash == "" && referralCode == "" && openCampaignID != "" {
		var reserveErr error
		openReservation, reserveErr = reserveOpenRegistrationSlot(userID, openCampaignID, time.Now())
		if reserveErr != nil {
			switch {
			case errors.Is(reserveErr, errOpenRegistrationFull):
				telegram.ReplyText(bot, chatID, "❌ 本轮开放注册名额刚刚已满，请使用邀请码注册。")
			case errors.Is(reserveErr, errOpenRegistrationExpired), errors.Is(reserveErr, errOpenRegistrationUnavailable):
				telegram.ReplyText(bot, chatID, "❌ 本轮开放注册已结束，请使用邀请码注册。")
			default:
				log.Printf("⚠️ 开放注册名额预占失败: user=%d campaign=%s err=%s", userID, textfmt.FormatPlainValue(openCampaignID), textfmt.FormatPlainError(reserveErr))
				telegram.ReplyText(bot, chatID, "❌ 开放注册名额暂时无法锁定，请稍后重试或使用邀请码。")
			}
			telegram.ClearSession(userID)
			return
		}
	}

	var reservedInvite model.InviteCode
	if inviteHash != "" {
		var reserveErr error
		reservedInvite, reserveErr = account.ReserveInviteCodeForRegistrationWithAudit(userID, inviteHash)
		if reserveErr != nil {
			if errors.Is(reserveErr, storage.ErrCodeOwnerMismatch) {
				telegram.ReplyText(bot, chatID, "❌ 该邀请码仅限当前持有人使用；转让请通过交易行。")
				telegram.ClearSession(userID)
				return
			}
			telegram.ReplyText(bot, chatID, "❌ 哎呀手慢了！这个邀请码刚刚已被他人抢先使用。")
			telegram.ClearSession(userID)
			return
		}
	}

	telegram.ReplyText(bot, chatID, "⏳ 正在连接服务器为您开户...")
	id, err := abs.DefaultClient.RegisterUser(username, password)
	if err != nil {
		var releaseErr error
		if openReservation.ID != 0 {
			if openErr := releaseOpenRegistrationReservation(openReservation.ID, userID, "abs_register_failed"); openErr != nil {
				log.Printf("⚠️ ABS 开户失败后开放注册名额释放失败: user=%d reservation=%d err=%s", userID, openReservation.ID, textfmt.FormatPlainError(openErr))
				telegram.ReplyText(bot, chatID, "❌ 开户失败，且开放注册名额释放异常。系统已记录，请联系管理员核查。")
				telegram.ClearSession(userID)
				return
			}
		}
		if inviteHash != "" {
			releaseErr = account.ReleaseInviteCodeReservationWithAudit(userID, inviteHash, "abs_register_failed")
			if releaseErr != nil {
				log.Printf("⚠️ ABS 开户失败后邀请码退回失败: user=%d invite_id=%d err=%s release_err=%s",
					userID, reservedInvite.ID, textfmt.FormatPlainError(err), textfmt.FormatPlainError(releaseErr))
				telegram.ReplyText(bot, chatID, "❌ 开户失败，且邀请码退回失败。系统已记录异常，请联系管理员核查后再重试。")
				telegram.ClearSession(userID)
				return
			}
		}

		retryHint := "请稍后重试。"
		if inviteHash != "" {
			retryHint = "🔄 邀请码已退回，请稍后重试。"
		}
		telegram.ReplyText(bot, chatID, "❌ 开户失败: "+textfmt.FormatMarkdownError(err)+"\n"+retryHint)
		return
	}

	var expPtr *time.Time
	if config.AppConfig.AccountValidDays > 0 {
		exp := time.Now().AddDate(0, 0, config.AppConfig.AccountValidDays)
		expPtr = &exp
	}

	dbErr := storage.DB.Transaction(func(tx *gorm.DB) error {
		if referralCode != "" {
			_, err := account.CreateReferralTrialAccountInTx(tx, userID, username, id, secCodeHash, referralCode, time.Now())
			return err
		}

		var existU model.User
		err := tx.Where("telegram_id = ?", userID).First(&existU).Error

		if err == nil {
			updates := map[string]interface{}{
				"username":      username,
				"abs_user_id":   id,
				"security_code": secCodeHash,
				"status":        "active",
				"is_suspended":  false,
				"account_type":  storage.AccountTypeFormal,
			}

			if nextExpireAt, shouldUpdateExpireAt := storage.RegistrationExpireAtForExistingUser(existU.ExpireAt, expPtr); shouldUpdateExpireAt {
				if nextExpireAt == nil {
					updates["expire_at"] = nil
				} else {
					updates["expire_at"] = nextExpireAt
				}
			}

			userRes := tx.Model(&model.User{}).
				Where("id = ? AND telegram_id = ?", existU.ID, userID).
				Updates(updates)
			if userRes.Error != nil {
				return userRes.Error
			}
			if userRes.RowsAffected == 0 {
				return fmt.Errorf("REGISTRATION_USER_STATE_CHANGED")
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			user := model.User{
				TelegramID:   userID,
				Username:     username,
				AbsUserID:    id,
				SecurityCode: secCodeHash,
				ExpireAt:     expPtr,
				Status:       "active",
				IsSuspended:  false,
				AccountType:  storage.AccountTypeFormal,
			}
			if err := books.CreateRegisteredUserInTx(tx, &user); err != nil {
				return err
			}
		} else {
			return err
		}

		if openReservation.ID != 0 {
			if err := completeOpenRegistrationReservationInTx(tx, openReservation.ID, userID, time.Now()); err != nil {
				return err
			}
			if err := storage.WriteAuditLogInTx(tx, userID, "OPEN_REGISTRATION_COMPLETE", openCampaignID, 0,
				fmt.Sprintf("user %s(%d) completed open registration abs_user_id=%s", textfmt.FormatPlainValue(username), userID, textfmt.FormatPlainValue(id))); err != nil {
				return err
			}
		}

		if reservedInvite.ID != 0 {
			if err := account.CompleteInviteCodeReservationInTx(tx, userID, reservedInvite.ID); err != nil {
				return err
			}
			return storage.WriteAuditLogInTx(
				tx,
				userID,
				"USE_INVITE_CODE",
				fmt.Sprintf("invite_code_id=%d", reservedInvite.ID),
				0,
				fmt.Sprintf("user %s(%d) completed registration with invite code %s abs_user_id=%s",
					textfmt.FormatPlainValue(username), userID, textfmt.FormatPlainValue(reservedInvite.CodePreview), textfmt.FormatPlainValue(id)),
			)
		}
		return nil
	})

	if dbErr != nil {
		rollbackErr := abs.DefaultClient.DeleteUser(id)

		if rollbackErr != nil && !abs.IsAbsNotFoundError(rollbackErr) {
			telegram.ReplyText(bot, chatID, fmt.Sprintf(
				"❌ **注册中止！**\n\nABS 已创建账号，但本地安全档案写入失败：%s\n\n⚠️ 系统尝试回滚 ABS 账号也失败：%s\n请立刻联系管理员处理，避免产生遗孀账号。",
				textfmt.FormatMarkdownError(dbErr),
				textfmt.FormatMarkdownError(rollbackErr),
			))
			return
		}

		if openReservation.ID != 0 {
			if releaseErr := releaseOpenRegistrationReservation(openReservation.ID, userID, "local_registration_failed"); releaseErr != nil {
				log.Printf("⚠️ 本地注册失败后开放注册名额释放失败: user=%d reservation=%d err=%s", userID, openReservation.ID, textfmt.FormatPlainError(releaseErr))
				telegram.ReplyText(bot, chatID, "❌ 本地开户注册失败，ABS 已回滚，但开放注册名额释放异常，请联系管理员核查。")
				telegram.ClearSession(userID)
				return
			}
		}

		if referralCode != "" {
			switch {
			case errors.Is(dbErr, storage.ErrReferralDailyLimit):
				telegram.ReplyText(bot, chatID, "⚠️ 该邀请链接今日新人体验名额已满，请明天再试。")
			case errors.Is(dbErr, storage.ErrReferralAlreadyTried):
				telegram.ReplyText(bot, chatID, "⚠️ 您已经领取过新人体验，不能重复领取。")
			case errors.Is(dbErr, storage.ErrReferralSelfInvite):
				telegram.ReplyText(bot, chatID, "❌ 不能使用自己的邀请链接注册新人体验。")
			case errors.Is(dbErr, storage.ErrReferralInvalidCode), errors.Is(dbErr, storage.ErrReferralInviterNotEligible):
				telegram.ReplyText(bot, chatID, "❌ 邀请链接无效、已停用，或邀请者暂不具备邀请资格。")
			default:
				log.Printf("⚠️ 邀请链接注册本地归因失败: user=%d err=%s", userID, textfmt.FormatPlainError(dbErr))
				telegram.ReplyText(bot, chatID, "❌ 新人体验注册失败，本次 ABS 账号已回滚，请稍后重试。")
			}
			telegram.ClearSession(userID)
			return
		}

		if inviteHash != "" {
			if releaseErr := account.ReleaseInviteCodeReservationWithAudit(userID, inviteHash, "local_registration_failed"); releaseErr != nil {
				log.Printf("⚠️ 本地注册失败后邀请码退回失败: user=%d invite_id=%d err=%s",
					userID, reservedInvite.ID, textfmt.FormatPlainError(releaseErr))
				telegram.ReplyText(bot, chatID, fmt.Sprintf(
					"❌ 注册失败：本地安全档案写入失败，系统已回滚 ABS 账号，但邀请码退回失败。\n\n错误详情：%s\n请联系管理员核查后再重试。",
					textfmt.FormatMarkdownError(dbErr),
				))
				return
			}
		}

		retryHint := "请稍后重试。"
		if inviteHash != "" {
			retryHint = "🔄 邀请码已退回，请稍后重试。"
		}
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"❌ 注册失败：本地安全档案写入失败，系统已自动回滚 ABS 账号。\n\n错误详情：%s\n%s",
			textfmt.FormatMarkdownError(dbErr),
			retryHint,
		))
		return
	}

	storage.CacheTelegramDisplayName(msg.From)
	if referralCode != "" {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("🎉 新人体验注册成功。\n\n已获得 `%d` 天听书体验权限。体验期内累计听书满 `%.0f` 小时后，系统会**自动**为您延长 `%d` 天体验并私信提醒，无需手动领取。", storage.ReferralTrialDays, storage.ReferralTaskHours, storage.ReferralTrialDays))
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, "🎉 注册成功！")

	telegram.ClearSession(userID)

}
