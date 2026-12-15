package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"

	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleGenInviteCount() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	count, err := strconv.Atoi(text)
	if err != nil || count <= 0 || count > 100 {
		telegram.ReplyText(bot, chatID, "❌ 请输入有效数量，范围 1-100：")
		return
	}

	session.SetTemp("invite_count", strconv.Itoa(count))
	r.handleGenInviteReason()
}

func (r privateRequest) handleGenInviteReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	count, err := strconv.Atoi(session.GetTemp("invite_count"))
	if err != nil || count <= 0 || count > 100 {
		telegram.ReplyText(bot, chatID, "❌ 邀请码生成数量状态异常，已中止。请重新发起生成流程。")
		telegram.ClearSession(userID)
		return
	}
	session.SetTemp("invite_reason", reason)
	session.SetStep("WAITING_CONFIRM_GEN_INVITE")

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **批量生成邀请码二次确认**\n\n数量：`%d`\n原因：`%s`\n\n确认生成请回复：`确认生成邀请码`\n取消请回复：`取消`",
		count,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmGenInvite() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认生成邀请码" {
		telegram.ReplyText(bot, chatID, "🛑 已取消生成邀请码。")
		telegram.ClearSession(userID)
		return
	}

	count, err := strconv.Atoi(session.GetTemp("invite_count"))
	if err != nil || count <= 0 || count > 100 {
		telegram.ReplyText(bot, chatID, "❌ 邀请码生成数量状态异常，已中止。请重新发起生成流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("invite_reason")

	_, err = generateInviteCodesWithAudit(userID, count, reason)
	if err != nil {
		if errors.Is(err, errAdminCodeDeliveryPending) {
			replayPendingAdminCodes(bot, userID)
			telegram.ClearSession(userID)
			return
		}
		log.Printf("⚠️ 批量生成邀请码失败: actor=%d count=%d err=%s", userID, count, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 邀请码生成失败，未创建任何新卡密，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	if !replayPendingAdminCodes(bot, userID) {
		telegram.ReplyText(bot, chatID, "⚠️ 卡密已创建，但交付记录暂不可用，请联系管理员核查。")
	}
	telegram.ClearSession(userID)
}

func (r privateRequest) handleGenRenewDays() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	days, err := strconv.Atoi(text)
	if err != nil || days <= 0 || days > 365 {
		telegram.ReplyText(bot, chatID, "❌ 天数输入错误，允许范围 1-365：")
		return
	}

	session.SetTemp("days", strconv.Itoa(days))
	session.SetStep("WAITING_GEN_RENEW_COUNT")
	telegram.ReplyText(bot, chatID, fmt.Sprintf("🔢 确认面额为 `%d` 天。请输入生成的卡密张数，范围 1-100：", days))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleGenRenewCount() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	count, err := strconv.Atoi(text)
	if err != nil || count <= 0 || count > 100 {
		telegram.ReplyText(bot, chatID, "❌ 张数限制 1-100：")
		return
	}

	session.SetTemp("renew_count", strconv.Itoa(count))
	r.handleGenRenewReason()
}

func (r privateRequest) handleGenRenewReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	days, err := strconv.Atoi(session.GetTemp("days"))
	if err != nil || days <= 0 || days > 365 {
		telegram.ReplyText(bot, chatID, "❌ 续期卡天数状态异常，已中止。请重新发起生成流程。")
		telegram.ClearSession(userID)
		return
	}
	count, err := strconv.Atoi(session.GetTemp("renew_count"))
	if err != nil || count <= 0 || count > 100 {
		telegram.ReplyText(bot, chatID, "❌ 续期卡生成数量状态异常，已中止。请重新发起生成流程。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("renew_reason", reason)
	session.SetStep("WAITING_CONFIRM_GEN_RENEW")

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **批量生成续期卡二次确认**\n\n面额：`%d` 天\n数量：`%d` 张\n原因：`%s`\n\n确认生成请回复：`确认生成续期卡`\n取消请回复：`取消`",
		days,
		count,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmGenRenew() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认生成续期卡" {
		telegram.ReplyText(bot, chatID, "🛑 已取消生成续期卡。")
		telegram.ClearSession(userID)
		return
	}

	days, err := strconv.Atoi(session.GetTemp("days"))
	if err != nil || days <= 0 || days > 365 {
		telegram.ReplyText(bot, chatID, "❌ 续期卡天数状态异常，已中止。请重新发起生成流程。")
		telegram.ClearSession(userID)
		return
	}
	count, err := strconv.Atoi(session.GetTemp("renew_count"))
	if err != nil || count <= 0 || count > 100 {
		telegram.ReplyText(bot, chatID, "❌ 续期卡生成数量状态异常，已中止。请重新发起生成流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("renew_reason")

	_, err = generateRenewCodesWithAudit(userID, days, count, reason)
	if err != nil {
		if errors.Is(err, errAdminCodeDeliveryPending) {
			replayPendingAdminCodes(bot, userID)
			telegram.ClearSession(userID)
			return
		}
		log.Printf("⚠️ 批量生成续期卡失败: actor=%d days=%d count=%d err=%s", userID, days, count, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 续期卡生成失败，未创建任何新卡密，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	if !replayPendingAdminCodes(bot, userID) {
		telegram.ReplyText(bot, chatID, "⚠️ 卡密已创建，但交付记录暂不可用，请联系管理员核查。")
	}
	telegram.ClearSession(userID)

}
