package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleSimulateExpire() {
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
		telegram.ReplyText(bot, chatID, "❌ 格式错误，请输入纯数字 TG ID。")
		return
	}
	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 禁止将自己强制设为过期。")
		telegram.ClearSession(userID)
		return
	}
	if storage.GetUserRole(tgtID) == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户是超级管理员，禁止模拟过期。")
		telegram.ClearSession(userID)
		return
	}

	var tUser model.User
	if err := storage.DB.Where("telegram_id = ?", tgtID).First(&tUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 查无此人。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 模拟过期目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("simulate_expire_tgt_uid", strconv.FormatInt(tgtID, 10))
	session.SetTemp("simulate_expire_tgt_name", tUser.GroupDisplayLabel())
	r.handleSimulateExpireReason()
}

func (r privateRequest) handleSimulateExpireReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	tgtID := session.GetTemp("simulate_expire_tgt_uid")
	targetUserID, _ := strconv.ParseInt(tgtID, 10, 64)
	targetName := session.GetTemp("simulate_expire_tgt_name")
	session.SetTemp("simulate_expire_reason", reason)
	session.SetStep("WAITING_CONFIRM_SIMULATE_EXPIRE")
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **模拟过期二次确认**\n\n目标用户：%s\nTG ID：`%s`\n原因：`%s`\n\n此操作会把用户到期时间改为昨天，并解除本地封禁状态，后续生命周期巡检会按过期账号处理。\n确认执行请回复：`确认模拟过期`\n取消请回复：`取消`",
		textfmt.TelegramNameMention(targetUserID, targetName, textfmt.TelegramNameMaxUTF16),
		tgtID,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmSimulateExpire() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认模拟过期" {
		telegram.ReplyText(bot, chatID, "🛑 已取消模拟过期。")
		telegram.ClearSession(userID)
		return
	}

	tgtID, err := strconv.ParseInt(session.GetTemp("simulate_expire_tgt_uid"), 10, 64)
	if err != nil || tgtID == 0 {
		telegram.ReplyText(bot, chatID, "❌ 模拟过期会话状态异常，已中止。请重新发起流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("simulate_expire_reason")

	if tgtID == userID {
		telegram.ReplyText(bot, chatID, "❌ 禁止将自己强制设为过期。")
		telegram.ClearSession(userID)
		return
	}
	if storage.GetUserRole(tgtID) == "super_admin" {
		telegram.ReplyText(bot, chatID, "❌ 目标用户是超级管理员，操作中止。")
		telegram.ClearSession(userID)
		return
	}

	status, _, err := simulateExpireWithAudit(userID, tgtID, reason)
	if err != nil {
		log.Printf("⚠️ 模拟过期失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 模拟过期写入失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	switch status {
	case adminMutationSelf:
		telegram.ReplyText(bot, chatID, "❌ 禁止将自己强制设为过期。")
		telegram.ClearSession(userID)
		return
	case adminMutationNotFound:
		telegram.ReplyText(bot, chatID, "❌ 查无此人。")
		telegram.ClearSession(userID)
		return
	case adminMutationTargetSuperAdmin:
		telegram.ReplyText(bot, chatID, "❌ 目标用户是超级管理员，操作中止。")
		telegram.ClearSession(userID)
		return
	case adminMutationTargetStateChanged:
		telegram.ReplyText(bot, chatID, "⚠️ 目标用户状态已变化，请重新发起模拟过期流程。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("⏱️ %s 的账号已被设置为过期。\nTG ID：`%d`", textfmt.TelegramNameMention(tgtID, storage.GroupNameIn(storage.DB, tgtID, ""), textfmt.TelegramNameMaxUTF16), tgtID))
	telegram.ClearSession(userID)
}

func (r privateRequest) handleCleanWidowsReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	idsStr := session.GetTemp("widow_ids")
	ids := strings.Split(idsStr, ",")

	session.SetTemp("widow_reason", reason)
	session.SetStep("WAITING_CONFIRM_CLEAN_WIDOWS")

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"🚨 **清理遗孀二次确认**\n\n待清理数量：`%d`\n原因：`%s`\n\n此操作会硬删除 ABS 服务端账号，不可逆。\n确认执行请回复：`确认清理`\n取消请回复：`取消`",
		len(ids),
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmCleanWidows() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text == "确认清理" {
		processingMsg, sendErr := telegram.SendAutoDelete(bot, tgbotapi.NewMessage(chatID, "💥 正在执行物理清除，请勿操作机器人...\n由于账号可能较多，这可能需要几分钟时间。"))
		if sendErr != nil {
			log.Printf("发送遗孀清理进度消息失败: chat=%d err=%s", chatID, textfmt.FormatTelegramSendError(sendErr))
		}

		idsStr := session.GetTemp("widow_ids")
		reason := session.GetTemp("widow_reason")
		ids := strings.Split(idsStr, ",")

		go func(targetIDs []string, msgID int, reason string) {
			successCount := 0
			failCount := 0
			skippedCount := 0

			for _, id := range targetIDs {
				if id != "" {
					if deleted, err := deleteOrphanAccount(userID, id); err != nil {
						failCount++
					} else if deleted {
						successCount++
					} else {
						skippedCount++
					}
					time.Sleep(150 * time.Millisecond)
				}
			}

			auditErr := storage.WriteAuditLogInTx(storage.DB, userID, "CLEAN_WIDOWS", "ABS", 0, fmt.Sprintf("清理遗孀账号，目标 %d 个，成功 %d 个，失败 %d 个，已绑定或受保护跳过 %d 个，原因：%s", len(targetIDs), successCount, failCount, skippedCount, textfmt.FormatPlainValue(reason)))
			if auditErr != nil {
				log.Printf("⚠️ 遗孀清理审计写入失败: actor=%d targets=%d success=%d fail=%d err=%s", userID, len(targetIDs), successCount, failCount, textfmt.FormatPlainError(auditErr))
				telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 遗孀清理已执行，但 CLEAN_WIDOWS 审计写入失败。\n执行人：%d\n目标：%d\n成功：%d\n失败：%d\n错误：%s\n请立即人工核查。", userID, len(targetIDs), successCount, failCount, textfmt.FormatPlainError(auditErr)))
			}

			finalText := fmt.Sprintf("✅ **大清洗完成！**\n成功抹除了 `%d` 个遗孀账号。\n失败：`%d` 个。\n已绑定或受保护，跳过：`%d` 个。", successCount, failCount, skippedCount)
			if auditErr != nil {
				finalText += "\n\n⚠️ 审计写入失败，已通知超级管理员人工核查。"
			}
			editMsg := tgbotapi.NewEditMessageText(chatID, msgID, finalText)
			editMsg.ParseMode = "Markdown"
			if _, err := bot.Request(editMsg); err != nil {
				log.Printf("编辑遗孀清理进度消息失败: chat=%d message=%d err=%s", chatID, msgID, textfmt.FormatTelegramSendError(err))
			}
		}(ids, processingMsg.MessageID, reason)

	} else {
		telegram.ReplyText(bot, chatID, "🛑 已中止清理任务，遗孀们松了一口气。")
	}

	telegram.ClearSession(userID)

}
