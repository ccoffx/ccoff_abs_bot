package app

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleExchangeChoice() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text == "1" {
		invPrice, err := storage.GetConfigIntChecked("invite_price", 300)
		if err != nil {
			log.Printf("⚠️ 兑换邀请码价格配置读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 邀请码价格配置暂时读取失败，本次交易未扣除积分，请稍后重试。")
			telegram.ClearSession(userID)
			return
		}

		var code string
		var txCode string

		err = storage.DB.Transaction(func(tx *gorm.DB) error {
			txCode = ""
			if err := ensureNoPendingExchangeCodeReceiptInTx(tx, userID); err != nil {
				return err
			}
			// 1. 原子扣除兑换所需积分并写入流水。
			if err := storage.ApplyPointDeltaInTx(
				tx,
				userID,
				-invPrice,
				"exchange_invite",
				fmt.Sprintf("兑换邀请码，消耗 %d 积分", invPrice),
				"exchange",
				"invite",
			); err != nil {
				if errors.Is(err, storage.ErrPointsNotEnough) {
					return storage.ErrInsufficientPoints
				}
				return err
			}

			// 2. 生成邀请码并写入数据库。失败则事务回滚，积分不会被扣。
			for i := 0; i < 5; i++ {
				candidateCode := security.GenerateRandomCode(16)

				if err := storage.CreateInviteCodeRecordWithMeta(tx, candidateCode, storage.RenewCodeSourcePointExchange, userID); err == nil {
					txCode = candidateCode
					break
				} else {
					if storage.IsUniqueConstraintError(err) {
						continue
					}
					return err
				}
			}

			if txCode == "" {
				return storage.ErrCreateInviteCodeFailed
			}
			return createExchangeCodeReceiptInTx(tx, userID, "invite", txCode, invPrice)
		})
		if err == nil {
			code = txCode
		}

		if err != nil {
			if errors.Is(err, errExchangeCodeDeliveryPending) {
				replayPendingExchangeCode(bot, userID)
				telegram.ClearSession(userID)
				return
			}
			switch storage.AssetCreationErrorCode(err) {
			case "USER_NOT_FOUND":
				telegram.ReplyText(bot, chatID, "❌ 未检测到您的积分账户，请先完成注册、绑定或签到初始化账户。")
			case "INSUFFICIENT_POINTS":
				telegram.ReplyText(bot, chatID, "❌ 您的积分储备余额不足，兑换失败。")
			case "CREATE_INVITE_CODE_FAILED":
				telegram.ReplyText(bot, chatID, "❌ 邀请码生成失败，本次交易未扣除积分，请稍后重试。")
			case "SECURITY_PEPPER_NOT_CONFIGURED":
				telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
			default:
				log.Printf("❌ 兑换邀请码事务失败: user=%d price=%d err=%s", userID, invPrice, textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 兑换失败，本次交易未扣除积分，请稍后重试。")
			}

			telegram.ClearSession(userID)
			return
		}
		found, deliveryErr := deliverPendingExchangeCodeReceipt(bot, userID)
		if deliveryErr != nil || !found {
			log.Printf("⚠️ 邀请码兑换后交付失败: user=%d err=%s", userID, textfmt.FormatPlainError(deliveryErr))
			telegram.ReplyText(bot, chatID, "⚠️ 卡密已兑换，暂未确认送达。请稍后重新进入“积分兑换”取回，系统不会重复扣分。")
			telegram.ClearSession(userID)
			return
		}

		inviteHash := security.HashSensitiveToken(code)
		useMode, modeErr := account.DetermineExchangeInviteUseMode(userID)
		if modeErr != nil {
			log.Printf("⚠️ 兑换邀请码后读取直接使用资格失败: user=%d err=%s", userID, textfmt.FormatPlainError(modeErr))
		}
		if inviteHash != "" && modeErr == nil && useMode != account.ExchangeInviteUseNone {
			session.SetTemp("exchange_invite_hash", inviteHash)
			session.SetTemp("exchange_invite_preview", security.MaskSecret(code))
			session.SetTemp("exchange_invite_mode", string(useMode))
			session.SetStep("WAITING_EXCHANGE_INVITE_USE_CONFIRM")
			telegram.UserSessions.Store(userID, session)

			if useMode == account.ExchangeInviteUseTrial {
				telegram.ReplyText(bot, chatID, "检测到你当前是新人体验账号，可直接使用刚收到的邀请码转为正式账号。\n\n确认使用请回复：`确认使用邀请码`\n暂不使用请回复：`取消`。")
			} else {
				telegram.ReplyText(bot, chatID, "检测到你尚未注册 ABS 账号，可直接使用刚收到的邀请码进入开户注册流程，并跳过再次输入邀请码。\n\n确认开户注册请回复：`确认使用邀请码`\n暂不使用请回复：`取消`。")
			}
			return
		}

		telegram.ClearSession(userID)
		return

	} else if text == "2" {
		renPrice, err := storage.GetConfigIntChecked("renew_price", 150)
		if err != nil {
			log.Printf("⚠️ 兑换续期卡价格配置读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 续期卡价格配置暂时读取失败，本次交易未扣除积分，请稍后重试。")
			telegram.ClearSession(userID)
			return
		}

		var code string
		var txCode string
		const renewDays = 30

		err = storage.DB.Transaction(func(tx *gorm.DB) error {
			txCode = ""
			if err := ensureNoPendingExchangeCodeReceiptInTx(tx, userID); err != nil {
				return err
			}
			// 1. 原子扣除兑换所需积分并写入流水。
			if err := storage.ApplyPointDeltaInTx(
				tx,
				userID,
				-renPrice,
				"exchange_renew",
				fmt.Sprintf("兑换 %d 天续期卡，消耗 %d 积分", renewDays, renPrice),
				"exchange",
				"renew",
			); err != nil {
				if errors.Is(err, storage.ErrPointsNotEnough) {
					return storage.ErrInsufficientPoints
				}
				return err
			}

			// 2. 生成续期卡并写入数据库。失败则事务回滚，积分不会被扣。
			for i := 0; i < 5; i++ {
				candidateCode := fmt.Sprintf("R%d-%s", renewDays, security.GenerateRandomCode(16))

				if err := storage.CreateRenewCodeRecordWithMeta(tx, candidateCode, renewDays, storage.RenewCodeSourcePointExchange, userID); err == nil {
					txCode = candidateCode
					break
				} else {
					if storage.IsUniqueConstraintError(err) {
						continue
					}
					return err
				}
			}

			if txCode == "" {
				return storage.ErrCreateRenewCodeFailed
			}
			return createExchangeCodeReceiptInTx(tx, userID, "renew", txCode, renPrice)
		})
		if err == nil {
			code = txCode
		}

		if err != nil {
			if errors.Is(err, errExchangeCodeDeliveryPending) {
				replayPendingExchangeCode(bot, userID)
				telegram.ClearSession(userID)
				return
			}
			switch storage.AssetCreationErrorCode(err) {
			case "USER_NOT_FOUND":
				telegram.ReplyText(bot, chatID, "❌ 未检测到您的积分账户，请先完成注册、绑定或签到初始化账户。")
			case "INSUFFICIENT_POINTS":
				telegram.ReplyText(bot, chatID, "❌ 您的积分储备余额不足，兑换失败。")
			case "CREATE_RENEW_CODE_FAILED":
				telegram.ReplyText(bot, chatID, "❌ 续期卡生成失败，本次交易未扣除积分，请稍后重试。")
			case "SECURITY_PEPPER_NOT_CONFIGURED":
				telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
			default:
				log.Printf("❌ 兑换续期卡事务失败: user=%d price=%d err=%s", userID, renPrice, textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 兑换失败，本次交易未扣除积分，请稍后重试。")
			}

			telegram.ClearSession(userID)
			return
		}
		found, deliveryErr := deliverPendingExchangeCodeReceipt(bot, userID)
		if deliveryErr != nil || !found {
			log.Printf("⚠️ 续期卡兑换后交付失败: user=%d err=%s", userID, textfmt.FormatPlainError(deliveryErr))
			telegram.ReplyText(bot, chatID, "⚠️ 卡密已兑换，暂未确认送达。请稍后重新进入“积分兑换”取回，系统不会重复扣分。")
			telegram.ClearSession(userID)
			return
		}

		renewHash := security.HashSensitiveToken(code)
		if renewHash != "" {
			session.SetTemp("exchange_renew_hash", renewHash)
			session.SetTemp("exchange_renew_preview", security.MaskSecret(code))
			session.SetStep("WAITING_EXCHANGE_RENEW_USE_CONFIRM")
			telegram.UserSessions.Store(userID, session)
			telegram.ReplyText(bot, chatID, fmt.Sprintf("是否现在直接使用刚收到的续期卡，为你的账号延长 `%d` 天？\n\n确认使用请回复：`确认使用续期卡`\n暂不使用请回复：`取消`。", renewDays))
			return
		}

		telegram.ClearSession(userID)
		return

	} else if text == "3" {
		telegram.ClearSession(userID)
		showTreasureShopHome(bot, msg.From, chatID)
		return

	} else {
		telegram.ReplyText(bot, chatID, "⚠️ 输入不识别。请输入数字 1 或 2，或发送 `取消`。")
		return
	}
}

func (r privateRequest) handleExchangeRenewUseConfirm() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text != "确认使用续期卡" {
		telegram.ReplyText(bot, chatID, "请回复 `确认使用续期卡`，或发送 `取消` 暂不使用。")
		return
	}
	if config.AppConfig.NoticeGroupID != 0 && !telegram.IsUserInGroupFresh(bot, userID, config.AppConfig.NoticeGroupID) {
		telegram.ReplyText(bot, chatID, "🚫 检测到您当前不在指定群组内，无法使用续期卡。卡密仍未消费，可稍后再试。")
		telegram.ClearSession(userID)
		return
	}

	renewHash := strings.TrimSpace(session.GetTemp("exchange_renew_hash"))
	if renewHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 续期卡确认会话已失效。卡密未被消费，请使用刚才收到的卡密手动续期。")
		telegram.ClearSession(userID)
		return
	}

	result, err := account.RedeemRenewCodeByHash(userID, renewHash)
	if err != nil {
		switch storage.RenewRedeemErrorCode(err) {
		case "INVALID_RENEW_CODE":
			telegram.ReplyText(bot, chatID, "❌ 卡密无效或已被消费。")
		case "USER_NOT_FOUND":
			telegram.ReplyText(bot, chatID, "⚠️ 未检测到有效账户。卡密仍未消费，请先注册或绑定账号。")
		case "PERMANENT_ACCOUNT_NO_RENEW":
			telegram.ReplyText(bot, chatID, "⚠️ 当前账号永久有效，无需续期。卡密仍未消费。")
		case "TRIAL_CANNOT_USE_RENEW_CODE":
			telegram.ReplyText(bot, chatID, "⚠️ 当前为新人体验账号，普通续期卡需使用正式邀请码转正后才能使用。卡密仍未消费。")
		case "CODE_OWNER_MISMATCH":
			telegram.ReplyText(bot, chatID, "⚠️ 这张续期卡归属异常，未执行核销。")
		case "SECURITY_PEPPER_NOT_CONFIGURED":
			telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
		default:
			log.Printf("⚠️ 兑换续期卡立即使用失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 续期失败，卡密未被消费，请稍后手动使用。")
		}
		telegram.ClearSession(userID)
		return
	}

	account.SendRenewRedeemResult(bot, chatID, userID, result)
	telegram.ClearSession(userID)
}

func (r privateRequest) handleExchangeInviteUseConfirm() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text != "确认使用邀请码" {
		telegram.ReplyText(bot, chatID, "请回复 `确认使用邀请码`，或发送 `取消` 暂不使用。")
		return
	}

	inviteHash := strings.TrimSpace(session.GetTemp("exchange_invite_hash"))
	if inviteHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 邀请码确认会话已失效。邀请码未被消费，请使用刚才收到的邀请码手动注册或转正。")
		telegram.ClearSession(userID)
		return
	}

	useMode, err := account.DetermineExchangeInviteUseMode(userID)
	if err != nil {
		log.Printf("⚠️ 兑换邀请码确认读取账号状态失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 账号状态暂时读取失败，邀请码未被消费，请稍后手动使用。")
		telegram.ClearSession(userID)
		return
	}

	switch useMode {
	case account.ExchangeInviteUseTrial:
		nextExpireAt, err := account.ConvertTrialToFormalWithInviteCode(userID, inviteHash)
		if err != nil {
			if errors.Is(err, storage.ErrCodeOwnerMismatch) {
				telegram.ReplyText(bot, chatID, "❌ 该邀请码仅限当前持有人使用；转让请通过交易行。")
				return
			}
			if errors.Is(err, storage.ErrInvalidInviteCode) {
				telegram.ReplyText(bot, chatID, "❌ 邀请码无效或已被使用，请使用刚才收到的邀请码重新确认。")
			} else if errors.Is(err, storage.ErrTrialFormalInviteOnly) {
				telegram.ReplyText(bot, chatID, "⚠️ 当前账号已不再是新人体验账号，邀请码未被消费。")
			} else {
				log.Printf("兑换邀请码立即转正失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 转正失败，邀请码未被消费，请稍后手动使用。")
			}
			telegram.ClearSession(userID)
			return
		}
		telegram.ReplyText(bot, chatID, formalAccountConversionText(nextExpireAt))
		telegram.ClearSession(userID)

	case account.ExchangeInviteUseRegister:
		session.SetTemp("invite_hash", inviteHash)
		session.SetTemp("invite_preview", session.GetTemp("exchange_invite_preview"))
		session.SetTemp("exchange_invite_hash", "")
		session.SetTemp("exchange_invite_preview", "")
		session.SetTemp("exchange_invite_mode", "")
		session.SetStep("WAITING_REG_USER")
		telegram.UserSessions.Store(userID, session)
		telegram.ReplyText(bot, chatID, "🎫 已为本次开户注册预填刚兑换的邀请码。\n\n📝 **第一步：请输入您想要的用户名**\n(⚠️ 仅限 3-20 位字母、数字、下划线)")

	default:
		telegram.ReplyText(bot, chatID, "⚠️ 当前账号已经拥有正式 ABS 账号，无需直接使用邀请码。邀请码未被消费。")
		telegram.ClearSession(userID)
	}

}
