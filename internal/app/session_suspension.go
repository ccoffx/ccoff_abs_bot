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

func (r privateRequest) handleSuspendUser() {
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
		telegram.ReplyText(bot, chatID, "❌ 警告：系统禁止对自己执行封禁操作！")
		telegram.ClearSession(userID)
		return
	}

	if storage.GetUserRole(tgtID) == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 警告：免死金牌生效，无法对超级管理员执行封禁操作！")
		telegram.ClearSession(userID)
		return
	}

	var tUser model.User
	if err := storage.DB.Where("telegram_id = ?", tgtID).First(&tUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 本地数据库查无此人。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 封禁入口目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	if tUser.AbsUserID == "" {
		telegram.ReplyText(bot, chatID, "⚠️ 该用户为幽灵账户（未绑定 ABS），无需封禁。")
		telegram.ClearSession(userID)
		return
	}

	newSuspendStatus := !tUser.IsSuspended
	actionText := "封禁/暂停"
	confirmText := "确认封禁"
	if !newSuspendStatus {
		actionText = "解封/恢复"
		confirmText = "确认解封"
	}

	session.SetTemp("suspend_tgt_uid", strconv.FormatInt(tgtID, 10))
	session.SetTemp("suspend_tgt_name", tUser.GroupDisplayLabel())
	session.SetTemp("suspend_new_status", fmt.Sprintf("%t", newSuspendStatus))
	session.SetTemp("suspend_confirm_text", confirmText)
	session.SetTemp("suspend_action_text", actionText)
	r.handleSuspendReason()
}

func (r privateRequest) handleSuspendReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	tgtID := session.GetTemp("suspend_tgt_uid")
	targetUserID, _ := strconv.ParseInt(tgtID, 10, 64)
	targetName := session.GetTemp("suspend_tgt_name")
	actionText := session.GetTemp("suspend_action_text")
	confirmText := session.GetTemp("suspend_confirm_text")

	session.SetTemp("suspend_reason", reason)
	session.SetStep("WAITING_CONFIRM_SUSPEND_USER")

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **封禁/解封二次确认**\n\n目标用户：%s\nTG ID：`%s`\n操作：`%s`\n原因：`%s`\n\n确认执行请回复：`%s`\n取消请回复：`取消`",
		textfmt.TelegramNameMention(targetUserID, targetName, textfmt.TelegramNameMaxUTF16),
		tgtID,
		textfmt.EscapeMarkdown(actionText),
		textfmt.EscapeMarkdown(reason),
		confirmText,
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmSuspendUser() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	confirmText := session.GetTemp("suspend_confirm_text")
	if text != confirmText {
		telegram.ReplyText(bot, chatID, "🛑 已取消封禁/解封操作。")
		telegram.ClearSession(userID)
		return
	}

	tgtID, err := strconv.ParseInt(session.GetTemp("suspend_tgt_uid"), 10, 64)
	if err != nil || tgtID == 0 {
		telegram.ReplyText(bot, chatID, "❌ 封禁/解封会话状态异常，已中止。请重新发起流程。")
		telegram.ClearSession(userID)
		return
	}
	reason, ok := storage.ValidateAdminReason(session.GetTemp("suspend_reason"))
	if !ok {
		telegram.ReplyText(bot, chatID, "❌ 封禁/解封原因异常，已中止。请重新发起流程。")
		telegram.ClearSession(userID)
		return
	}
	newSuspendRaw := session.GetTemp("suspend_new_status")
	if newSuspendRaw != "true" && newSuspendRaw != "false" {
		telegram.ReplyText(bot, chatID, "❌ 封禁/解封目标状态异常，已中止。请重新发起流程。")
		telegram.ClearSession(userID)
		return
	}
	newSuspendStatus := newSuspendRaw == "true"

	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 警告：系统禁止对自己执行封禁操作！")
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
		log.Printf("⚠️ 封禁确认目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	if tUser.Role == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户已经是超级管理员，操作中止。")
		telegram.ClearSession(userID)
		return
	}

	if tUser.AbsUserID == "" {
		telegram.ReplyText(bot, chatID, "⚠️ 该用户为幽灵账户（未绑定 ABS），无法同步服务端封禁状态。")
		telegram.ClearSession(userID)
		return
	}

	actionText := "封禁/暂停"
	auditAction := "SUSPEND_USER"
	if !newSuspendStatus {
		actionText = "解封/恢复"
		auditAction = "UNSUSPEND_USER"
	}

	if err := prepareAdminStatusChange(userID, tgtID, tUser.AbsUserID, newSuspendStatus, auditAction, reason); err != nil {
		log.Printf("管理员封禁状态同步失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		if auditErr := storage.WriteAuditLogInTx(storage.DB, userID, auditAction+"_FAILED", fmt.Sprintf("%d", tgtID), 0,
			fmt.Sprintf("用户 %s(%d) 执行%s时本地保护或 ABS 同步失败，原因：%s，错误：%s", textfmt.FormatPlainValue(tUser.Username), tgtID, actionText, textfmt.FormatPlainValue(reason), textfmt.FormatPlainError(err))); auditErr != nil {
			log.Printf("管理员封禁失败审计写入失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(auditErr))
			telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ %s同步失败，且失败审计写入失败。\n执行人：%d\n目标：%d\n同步错误：%s\n审计错误：%s", actionText, userID, tgtID, textfmt.FormatPlainError(err), textfmt.FormatPlainError(auditErr)))
		}
		telegram.ReplyText(bot, chatID, "❌ 权限同步失败，请稍后重试："+textfmt.FormatMarkdownError(err))
		telegram.ClearSession(userID)
		return
	}

	submitAdminStatusChange(bot, tgtID, true)
	telegram.ReplyText(bot, chatID, fmt.Sprintf("⏳ %s 的%s请求已保存，后台同步完成后会通知您。\nTG ID：`%d`", textfmt.TelegramNameMention(tgtID, storage.GroupNameIn(storage.DB, tgtID, ""), textfmt.TelegramNameMaxUTF16), actionText, tgtID))

	telegram.ClearSession(userID)

}
