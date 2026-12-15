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

func (r privateRequest) handlePromoteId() {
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
		telegram.ReplyText(bot, chatID, "请输入纯数字ID：")
		return
	}
	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 禁止授权自己为管理员。")
		telegram.ClearSession(userID)
		return
	}
	if storage.GetUserRole(tgtID) == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户已是超级管理员，无需授权。")
		telegram.ClearSession(userID)
		return
	}
	var tUser model.User
	if err := storage.DB.Where("telegram_id = ?", tgtID).First(&tUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 本地查无此人。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 授权管理员目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	if tUser.Role == "admin" {
		telegram.ReplyText(bot, chatID, "ℹ️ 目标用户已经是管理员，无需重复授权。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("promote_tgt_uid", strconv.FormatInt(tgtID, 10))
	session.SetTemp("promote_tgt_name", tUser.GroupDisplayLabel())
	r.handlePromoteReason()
}

func (r privateRequest) handlePromoteReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	tgtID := session.GetTemp("promote_tgt_uid")
	targetUserID, _ := strconv.ParseInt(tgtID, 10, 64)
	targetName := session.GetTemp("promote_tgt_name")
	session.SetTemp("promote_reason", reason)
	session.SetStep("WAITING_CONFIRM_PROMOTE")

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **授权管理员二次确认**\n\n目标用户：%s\nTG ID：`%s`\n原因：`%s`\n\n确认授权请回复：`确认授权管理员`\n取消请回复：`取消`",
		textfmt.TelegramNameMention(targetUserID, targetName, textfmt.TelegramNameMaxUTF16),
		tgtID,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmPromote() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认授权管理员" {
		telegram.ReplyText(bot, chatID, "🛑 已取消授权管理员。")
		telegram.ClearSession(userID)
		return
	}

	tgtID, err := strconv.ParseInt(session.GetTemp("promote_tgt_uid"), 10, 64)
	if err != nil || tgtID == 0 {
		telegram.ReplyText(bot, chatID, "❌ 授权会话状态异常，已中止。请重新发起授权流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("promote_reason")

	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 禁止授权自己为管理员。")
		telegram.ClearSession(userID)
		return
	}
	if storage.GetUserRole(tgtID) == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户已是超级管理员，无需授权。")
		telegram.ClearSession(userID)
		return
	}

	status, err := promoteAdminWithAudit(userID, tgtID, reason)
	if err != nil {
		log.Printf("⚠️ 授权管理员失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 授权失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	switch status {
	case adminMutationSelf:
		telegram.ReplyText(bot, chatID, "❌ 禁止授权自己为管理员。")
		telegram.ClearSession(userID)
		return
	case adminMutationNotFound:
		telegram.ReplyText(bot, chatID, "❌ 本地查无此人。")
		telegram.ClearSession(userID)
		return
	case adminMutationTargetSuperAdmin:
		telegram.ReplyText(bot, chatID, "❌ 目标用户已是超级管理员，无需授权。")
		telegram.ClearSession(userID)
		return
	case adminMutationAlreadyAdmin:
		telegram.ReplyText(bot, chatID, "ℹ️ 目标用户已经是管理员，无需重复授权。")
		telegram.ClearSession(userID)
		return
	case adminMutationTargetStateChanged:
		telegram.ReplyText(bot, chatID, "⚠️ 目标用户状态已变化，请重新发起授权流程。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("👑 晋升成功！%s 已成为【管理员】。\nTG ID：`%d`", textfmt.TelegramNameMention(tgtID, storage.GroupNameIn(storage.DB, tgtID, ""), textfmt.TelegramNameMaxUTF16), tgtID))
	telegram.ClearSession(userID)
}

func (r privateRequest) handleWhitelistId() {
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
		telegram.ReplyText(bot, chatID, "请输入纯数字：")
		return
	}
	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 禁止将自己加入白名单。")
		telegram.ClearSession(userID)
		return
	}

	var tUser model.User
	if err := storage.DB.Where("telegram_id = ?", tgtID).First(&tUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 查无此人。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 白名单目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	if tUser.Role == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 禁止将超级管理员加入白名单。")
		telegram.ClearSession(userID)
		return
	}

	if tUser.IsWhitelist {
		telegram.ReplyText(bot, chatID, "ℹ️ 目标用户已经在白名单中，无需重复设置。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("whitelist_tgt_uid", strconv.FormatInt(tgtID, 10))
	session.SetTemp("whitelist_tgt_name", tUser.GroupDisplayLabel())
	r.handleWhitelistReason()
}

func (r privateRequest) handleWhitelistReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	tgtID := session.GetTemp("whitelist_tgt_uid")
	targetUserID, _ := strconv.ParseInt(tgtID, 10, 64)
	targetName := session.GetTemp("whitelist_tgt_name")
	session.SetTemp("whitelist_reason", reason)
	session.SetStep("WAITING_CONFIRM_WHITELIST")
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **白名单二次确认**\n\n目标用户：%s\nTG ID：`%s`\n原因：`%s`\n\n加入白名单后，该用户将跳过账号生命周期封禁和自动清理。\n确认设置请回复：`确认设置白名单`\n取消请回复：`取消`",
		textfmt.TelegramNameMention(targetUserID, targetName, textfmt.TelegramNameMaxUTF16),
		tgtID,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmWhitelist() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认设置白名单" {
		telegram.ReplyText(bot, chatID, "🛑 已取消设置白名单。")
		telegram.ClearSession(userID)
		return
	}

	tgtID, err := strconv.ParseInt(session.GetTemp("whitelist_tgt_uid"), 10, 64)
	if err != nil || tgtID == 0 {
		telegram.ReplyText(bot, chatID, "❌ 白名单会话状态异常，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("whitelist_reason")

	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 禁止将自己加入白名单。")
		telegram.ClearSession(userID)
		return
	}

	status, err := setWhitelistWithAudit(userID, tgtID, reason)
	if err != nil {
		log.Printf("⚠️ 设置白名单失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 设置白名单失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	switch status {
	case adminMutationSelf:
		telegram.ReplyText(bot, chatID, "❌ 禁止将自己加入白名单。")
		telegram.ClearSession(userID)
		return
	case adminMutationNotFound:
		telegram.ReplyText(bot, chatID, "❌ 查无此人。")
		telegram.ClearSession(userID)
		return
	case adminMutationTargetSuperAdmin:
		telegram.ReplyText(bot, chatID, "❌ 禁止将超级管理员加入白名单。")
		telegram.ClearSession(userID)
		return
	case adminMutationAlreadyWhitelisted:
		telegram.ReplyText(bot, chatID, "ℹ️ 目标用户已经在白名单中，无需重复设置。")
		telegram.ClearSession(userID)
		return
	case adminMutationTargetStateChanged:
		telegram.ReplyText(bot, chatID, "⚠️ 目标用户状态已变化，请重新发起白名单设置流程。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("🏳️ %s 已进入圣光白名单。\nTG ID：`%d`", textfmt.TelegramNameMention(tgtID, storage.GroupNameIn(storage.DB, tgtID, ""), textfmt.TelegramNameMaxUTF16), tgtID))
	telegram.ClearSession(userID)

}
