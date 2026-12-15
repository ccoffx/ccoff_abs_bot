package app

import (
	"errors"
	"log"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleBindUser() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	session.SetTemp("username", text)
	session.SetStep("WAITING_BIND_PASS")
	telegram.ReplyText(bot, chatID, "🔐 **请输入密码验权：**")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleBindPass() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	username := session.GetTemp("username")
	password := text
	// ABS 密码是外部服务凭据，验证失败必须持久化限速，防止通过 Bot 无限爆破。
	if locked, lockMessage := storage.AbsPasswordLockedMessage(userID); locked {
		telegram.ReplyText(bot, chatID, lockMessage)
		return
	}
	// 单飞：同一用户同时只允许一个 ABS 密码校验在途，防止连发消息绕过失败限速。
	if _, busy := storage.AbsPasswordVerifyInFlight.LoadOrStore(userID, struct{}{}); busy {
		telegram.ReplyText(bot, chatID, "⏳ 上一条密码正在校验中，请等结果出来再试。")
		return
	}
	telegram.ReplyText(bot, chatID, "⏳ 正在校验身份...")
	go func() {
		defer storage.AbsPasswordVerifyInFlight.Delete(userID)
		if locked, lockMessage := storage.AbsPasswordLockedMessage(userID); locked {
			telegram.ReplyText(bot, chatID, lockMessage)
			return
		}
		absID, err := abs.DefaultClient.VerifyUser(username, password)
		// 外部调用返回后重新获取用户锁，保证会话读写与消息处理串行；
		// 失败计数与会话变更都必须在锁内完成，杜绝并发互相覆盖。
		unlock := telegram.LockUser(userID)
		defer unlock()
		if err != nil {
			telegram.ReplyText(bot, chatID, "❌ 验证失败: "+textfmt.FormatMarkdownError(err)+"\n\n"+storage.RecordABSPasswordFailure(userID))
			return
		}
		storage.ResetABSPasswordFailures(userID)
		// 会话已被用户取消或重开（指针不一致）时丢弃本次结果，
		// 绝不复活已取消的绑定流程，避免后续消息被当作安全码消费。
		if cur, ok := telegram.UserSessions.Load(userID); !ok || cur != session {
			log.Printf("ℹ️ ABS 密码校验结果已丢弃（会话已变更）: user=%d", userID)
			return
		}
		var existingUser model.User
		existingErr := storage.DB.Where("username = ? AND abs_user_id != ?", username, "").First(&existingUser).Error
		if existingErr == nil {
			session.SetTemp("abs_id", absID)
			session.SetTemp("username", username)
			session.SetStep("WAITING_REBIND_SEC_AUTH")
			telegram.ReplyText(bot, chatID, "🔔 **检测到该资产已被绑定**\n请输入原先设置的 **安全码** 强制迁移：")
			telegram.UserSessions.Store(userID, session)
			return
		} else if !errors.Is(existingErr, gorm.ErrRecordNotFound) {
			log.Printf("⚠️ 绑定校验后读取既有绑定失败: user=%d username=%s err=%s", userID, textfmt.FormatPlainValue(username), textfmt.FormatPlainError(existingErr))
			telegram.ReplyText(bot, chatID, "❌ 本地绑定状态读取失败，请稍后重试。")
			return
		}
		session.SetTemp("abs_id", absID)
		session.SetTemp("username", username)
		session.SetStep("WAITING_BIND_CREATE_SEC")
		telegram.ReplyText(bot, chatID, "🛡️ 检测到首次接入，**请初始化一个安全码：**")
		telegram.UserSessions.Store(userID, session)
	}()
}

func (r privateRequest) handleRebindSecAuth() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	username := session.GetTemp("username")
	absID := session.GetTemp("abs_id")
	var oldUser model.User

	if err := storage.DB.Where("username = ?", username).First(&oldUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 未找到可迁移的本地档案。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 换绑安全码校验读取旧档案失败: user=%d username=%s err=%s", userID, textfmt.FormatPlainValue(username), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	if ok, errMsg := storage.VerifyUserSecurityCodeWithCooldown(userID, text, oldUser.SecurityCode); !ok {
		telegram.ReplyText(bot, chatID, errMsg)
		return
	}

	if err := account.RebindLocalUserWithAudit(userID, oldUser.ID, absID); err != nil {
		log.Printf("⚠️ 换绑本地档案或审计写入失败: user=%d target_id=%d abs=%s err=%s", userID, oldUser.ID, textfmt.FormatPlainValue(absID), textfmt.FormatPlainError(err))
		if errors.Is(err, account.ErrRebindAssetConflict) {
			telegram.ReplyText(bot, chatID, "❌ 目标 Telegram 已有冲突的独立资产，换绑已整体撤销，请联系管理员处理。")
		} else {
			telegram.ReplyText(bot, chatID, "❌ 换绑失败，请稍后重试。")
		}
		telegram.ClearSession(userID)
		return
	}

	storage.CacheTelegramDisplayName(msg.From)
	telegram.ReplyText(bot, chatID, "🎉 **数据安全迁移成功！换绑完成。**\n\n原有效期、积分和资产已原样恢复。")

	telegram.ClearSession(userID)
}

func (r privateRequest) handleBindCreateSec() {
	bot := r.bot
	msg := r.msg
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

	absID := session.GetTemp("abs_id")
	username := session.GetTemp("username")

	var expPtr *time.Time
	if config.AppConfig.AccountValidDays > 0 {
		exp := time.Now().AddDate(0, 0, config.AppConfig.AccountValidDays)
		expPtr = &exp
	}

	if err := account.BindLocalUserWithAudit(userID, username, absID, secCodeHash, expPtr); err != nil {
		log.Printf("⚠️ 绑定本地档案或审计写入失败: user=%d username=%s abs=%s err=%s",
			userID, textfmt.FormatPlainValue(username), textfmt.FormatPlainValue(absID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 绑定失败，该账号可能已存在本地档案，请尝试走换绑流程。")
		telegram.ClearSession(userID)
		return
	}

	storage.CacheTelegramDisplayName(msg.From)
	telegram.ReplyText(bot, chatID, "🎉 **挂载且安全档案构建成功！资产已同步合并。**")

	telegram.ClearSession(userID)

}
