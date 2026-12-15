package app

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleQueryCode() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}
	queryCode := strings.TrimSpace(text)
	queryHash := security.HashSensitiveToken(queryCode)
	if queryHash == "" {
		telegram.ReplyText(bot, chatID, "❌ 系统安全密钥未配置，请联系管理员。")
		telegram.ClearSession(userID)
		return
	}

	var foundType string
	var isUsed bool
	var usedByID int64
	displayCode := security.MaskSecret(queryCode)

	var invCode model.InviteCode
	inviteErr := storage.DB.Where("code_hash = ?", queryHash).First(&invCode).Error
	if inviteErr == nil {
		foundType = "🎫 专属邀请码"
		isUsed = invCode.IsUsed
		usedByID = invCode.UsedByID
		if invCode.CodePreview != "" {
			displayCode = invCode.CodePreview
		}
	} else if !errors.Is(inviteErr, gorm.ErrRecordNotFound) {
		log.Printf("⚠️ 卡密溯源邀请码读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(inviteErr))
		telegram.ReplyText(bot, chatID, "❌ 卡密查询失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	} else {
		var renCode model.RenewCode
		renewErr := storage.DB.Where("code_hash = ?", queryHash).First(&renCode).Error
		if renewErr == nil {
			foundType = fmt.Sprintf("💳 %d天续期卡", renCode.Days)
			isUsed = renCode.IsUsed
			usedByID = renCode.UsedByID
			if renCode.CodePreview != "" {
				displayCode = renCode.CodePreview
			}
		} else if errors.Is(renewErr, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "❌ 查无此码。请确认卡密输入正确，且是由本系统生成的。")
			telegram.ClearSession(userID)
			return
		} else {
			log.Printf("⚠️ 卡密溯源续期卡读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(renewErr))
			telegram.ReplyText(bot, chatID, "❌ 卡密查询失败，请稍后重试。")
			telegram.ClearSession(userID)
			return
		}
	}

	statusText := "🟢 **未使用** (可正常分发或使用)"
	useInfo := ""

	if isUsed {
		statusText = "🔴 **已使用/已核销**"
		var user model.User
		userErr := storage.DB.Where("telegram_id = ?", usedByID).First(&user).Error
		if userErr == nil {
			useInfo = fmt.Sprintf("\n👤 **使用者名称**: %s\n🆔 **使用者 TG ID**: `%d`", textfmt.TelegramNameMention(usedByID, user.GroupDisplayLabel(), textfmt.TelegramNameMaxUTF16), usedByID)
		} else if errors.Is(userErr, gorm.ErrRecordNotFound) {
			useInfo = fmt.Sprintf("\n👤 **使用者 TG ID**: `%d` (该用户可能已注销或退群)", usedByID)
		} else {
			log.Printf("⚠️ 卡密溯源使用者档案读取失败: admin=%d target=%d err=%s", userID, usedByID, textfmt.FormatPlainError(userErr))
			useInfo = fmt.Sprintf("\n👤 **使用者 TG ID**: `%d`\n👤 **使用者档案**: `读取失败`", usedByID)
		}
	}

	info := fmt.Sprintf("🔍 **卡密溯源档案**\n\n"+
		"🏷️ **资产类型**: %s\n"+
		"🔑 **卡密内容**: `%s`\n"+
		"🛡️ **当前状态**: %s%s",
		foundType, displayCode, statusText, useInfo)

	storage.WriteAuditLog(userID, "QUERY_CODE", foundType, fmt.Sprintf("查询卡密状态，类型：%s，是否使用：%t，使用者：%d", foundType, isUsed, usedByID))
	telegram.ReplyText(bot, chatID, info)
	telegram.ClearSession(userID)

}
