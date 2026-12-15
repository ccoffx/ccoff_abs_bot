package app

import (
	"errors"
	"log"
	"strings"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) menuAccount() bool {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if strings.Contains(text, "注册") || (strings.Contains(text, "邀请码") && !strings.Contains(text, "生成") && !strings.Contains(text, "价格")) {
		var u model.User
		err := storage.DB.Where("telegram_id = ? AND abs_user_id != ?", userID, "").First(&u).Error
		if err == nil {
			if storage.IsTrialAccount(u) {
				session.SetStep("WAITING_TRIAL_FORMAL_INVITE")
				telegram.ReplyText(bot, chatID, "🎫 当前为新人体验账号。\n\n请发送正式邀请码完成转正；转正后即可使用普通续期卡。")
				telegram.UserSessions.Store(userID, session)
				return true
			}
			telegram.ReplyText(bot, chatID, "⚠️ 您已经拥有正式账号了，无需重复注册。")
			return true
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("⚠️ 注册入口读取本地正式账号失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后再试。")
			return true
		}
		session.SetStep("WAITING_REG_USER")
		telegram.ReplyText(bot, chatID, "📝 **第一步：请输入您想要的用户名**\n(⚠️ 仅限 3-20 位字母、数字、下划线)")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "绑定") {
		var u model.User
		err := storage.DB.Where("telegram_id = ? AND abs_user_id != ?", userID, "").First(&u).Error
		if err == nil && u.Status != "unbound" {
			telegram.ReplyText(bot, chatID, "⚠️ 您当前已经绑定过正式账号了。")
			return true
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("⚠️ 绑定入口读取本地正式账号失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后再试。")
			return true
		}
		session.SetStep("WAITING_BIND_USER")
		telegram.ReplyText(bot, chatID, "🔗 **请输入您在有声书服的已有用户名：**")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "安全") {
		var u model.User
		if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "⚠️ 您还未绑定账户。")
			return true
		} else if err != nil {
			log.Printf("⚠️ 账户安全入口读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重试。")
			return true
		}
		textOut, markup := renderFeatureMenu("security", userID)
		sendMenuPanel(bot, chatID, textOut, markup)
		return true
	}

	if strings.Contains(text, "修改用户名") {
		var u model.User
		if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "⚠️ 您还未绑定账户。")
			return true
		} else if err != nil {
			log.Printf("⚠️ 修改用户名入口读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重试。")
			return true
		}
		if strings.TrimSpace(u.AbsUserID) == "" {
			telegram.ReplyText(bot, chatID, "⚠️ 您只有幽灵钱包，请先注册或绑定真实听书账号后再修改用户名。")
			return true
		}
		session.SetStep("WAITING_USERNAME_AUTH")
		telegram.ReplyText(bot, chatID, "🔒 **请输入您的安全码(PIN)以验证所有权：**")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "密码") {
		session.SetStep("WAITING_SAFETY_AUTH")
		telegram.ReplyText(bot, chatID, "🔒 **请输入您的安全码(PIN)以验证所有权：**")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "解绑") {
		session.SetStep("WAITING_UNBIND_AUTH")
		telegram.ReplyText(bot, chatID, "🔒 **请输入您的安全码(PIN)确认解绑：**")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "红包") {
		session.SetStep("WAITING_RED_POINTS")
		telegram.ReplyText(bot, chatID, "🧧 **欢迎发起社群积分红包**\n请输入红包的 **总积分金额** (最少10)：")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "续期卡") && !strings.Contains(text, "生成") && !strings.Contains(text, "价格") {
		session.SetStep("WAITING_RENEW_CODE")
		telegram.ReplyText(bot, chatID, "💳 请发送您的**续期卡密**：")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "注销") || strings.Contains(text, "删号") {
		session.SetStep("WAITING_DELETE_AUTH")
		telegram.ReplyText(bot, chatID, "⚠️ **高危操作警告**：此操作将硬删除本地记录及有声书服务端资产！\n\n请先输入您的安全码(PIN)验证身份。")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	return false
}
