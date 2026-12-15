package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleForceDeleteUser() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	tgtID, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		telegram.ReplyText(bot, chatID, "❌ 格式错误，请输入纯数字 TG ID：")
		return
	}

	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 警告：系统禁止执行物理自毁操作！")
		telegram.ClearSession(userID)
		return
	}

	if storage.GetUserRole(tgtID) == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 警告：免死金牌生效，无法抹除超级管理员！")
		telegram.ClearSession(userID)
		return
	}

	var tUser model.User
	if err := storage.DB.Where("telegram_id = ?", tgtID).First(&tUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 本地数据库查无此人。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 物理删号目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	if tUser.Role == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户已经是超级管理员，操作中止。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("delete_tgt_uid", strconv.FormatInt(tgtID, 10))
	session.SetTemp("delete_tgt_name", tUser.GroupDisplayLabel())
	r.handleForceDeleteReason()
}

func (r privateRequest) handleForceDeleteReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	tgtID := session.GetTemp("delete_tgt_uid")
	targetUserID, _ := strconv.ParseInt(tgtID, 10, 64)
	targetName := session.GetTemp("delete_tgt_name")

	session.SetTemp("delete_reason", reason)
	session.SetStep("WAITING_CONFIRM_FORCE_DELETE")

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"🚨 **物理删号二次确认**\n\n目标用户：%s\nTG ID：`%s`\n原因：`%s`\n\n此操作将删除 ABS 账号和本地资产，不可逆。\n确认执行请回复：`确认删除`\n取消请回复：`取消`",
		textfmt.TelegramNameMention(targetUserID, targetName, textfmt.TelegramNameMaxUTF16),
		tgtID,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmForceDelete() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认删除" {
		telegram.ReplyText(bot, chatID, "🛑 已取消物理删号。")
		telegram.ClearSession(userID)
		return
	}

	tgtID, err := strconv.ParseInt(session.GetTemp("delete_tgt_uid"), 10, 64)
	if err != nil || tgtID == 0 {
		telegram.ReplyText(bot, chatID, "❌ 删号会话状态异常，已中止。请重新发起物理删号流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("delete_reason")

	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 警告：系统禁止执行物理自毁操作！")
		telegram.ClearSession(userID)
		return
	}

	if storage.GetUserRole(tgtID) == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户已是超级管理员，操作中止。")
		telegram.ClearSession(userID)
		return
	}

	var tUser model.User
	if err := storage.DB.Where("telegram_id = ?", tgtID).First(&tUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 本地数据库查无此人。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 物理删号确认目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, "⏳ 正在执行跨端抹除协议...")

	if tUser.Role == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户已经是超级管理员，操作中止。")
		telegram.ClearSession(userID)
		return
	}

	if err := deleteAccountWithAudit(userID, tgtID, tUser.AbsUserID, "FORCE_DELETE_USER", func(deleted model.User) string {
		return fmt.Sprintf("物理删除用户 %s(%d)，ABS ID=%s，原因：%s", textfmt.FormatPlainValue(deleted.Username), tgtID, textfmt.FormatPlainValue(deleted.AbsUserID), textfmt.FormatPlainValue(reason))
	}); err != nil {
		log.Printf("⚠️ 管理员删号待重试: user=%d abs=%s err=%s", tgtID, textfmt.FormatPlainValue(tUser.AbsUserID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "⚠️ 删除暂未完成，本地档案已保留。请重试原删除操作；删除处理期间无法续期或换绑。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("🗑️ **处决完成**。%s 的 ABS 账号及本地资产已被删除。\nTG ID：`%d`", textfmt.TelegramNameMention(tgtID, tUser.GroupDisplayLabel(), textfmt.TelegramNameMaxUTF16), tgtID))

	telegram.ClearSession(userID)

}
