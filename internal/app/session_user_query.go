package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleQueryUser() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	var targetUser model.User
	foundUser := false

	cleanQuery := strings.TrimSpace(strings.TrimPrefix(text, "@"))

	if tgID, parseErr := strconv.ParseInt(cleanQuery, 10, 64); parseErr == nil {
		err := storage.DB.Where("telegram_id = ?", tgID).First(&targetUser).Error
		if err == nil {
			foundUser = true
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			err = storage.DB.Where("username = ?", cleanQuery).First(&targetUser).Error
			if err == nil {
				foundUser = true
			} else if errors.Is(err, gorm.ErrRecordNotFound) {
				foundUser = false
			} else {
				log.Printf("⚠️ 查询用户用户名回退读取失败: actor=%d query=%s err=%s", userID, textfmt.FormatPlainValue(cleanQuery), textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 用户档案读取失败，请稍后重试。")
				telegram.ClearSession(userID)
				return
			}
		} else {
			log.Printf("⚠️ 查询用户 TG ID 读取失败: actor=%d query=%s err=%s", userID, textfmt.FormatPlainValue(cleanQuery), textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 用户档案读取失败，请稍后重试。")
			telegram.ClearSession(userID)
			return
		}
	} else {
		err := storage.DB.Where("username = ?", cleanQuery).First(&targetUser).Error
		if err == nil {
			foundUser = true
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			foundUser = false
		} else {
			log.Printf("⚠️ 查询用户用户名读取失败: actor=%d query=%s err=%s", userID, textfmt.FormatPlainValue(cleanQuery), textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 用户档案读取失败，请稍后重试。")
			telegram.ClearSession(userID)
			return
		}
	}

	if !foundUser {
		telegram.ReplyText(bot, chatID, "❌ 数据库中未查找到该用户。")
		telegram.ClearSession(userID)
		return
	}

	status := account.ResolveUserAccountStatusDisplay(targetUser, time.Now(), account.AccountStatusDisplayAdmin, true).Text

	expText := "永久有效"
	if targetUser.IsWhitelist {
		expText = "🏳️ 白名单 (永久免保号清理)"
	} else if targetUser.ExpireAt != nil {
		expText = targetUser.ExpireAt.Format("2006-01-02 15:04:05")
	}

	realRole := storage.GetUserRole(targetUser.TelegramID)
	roleDisplay := "👤 普通用户"
	if realRole == "super_admin" {
		roleDisplay = "👑 超级管理员"
	} else if realRole == "admin" {
		roleDisplay = "🛠️ 管理员"
	}

	targetCul := game.GetOrCreateCultivation(targetUser.TelegramID)
	targetRealm := game.GetRealmName(targetCul)
	targetCultivationHoursText := "`读取失败`"
	targetTribulationFailsText := "`读取失败`"
	if targetCul != nil {
		targetCultivationHoursText = fmt.Sprintf("`%.1f`", targetCul.TotalAudioTime)
		targetTribulationFailsText = fmt.Sprintf("%d", targetCul.TribulationFails)
	} else {
		targetRealm = "`读取失败`"
	}

	absLogin := "未绑定"
	if strings.TrimSpace(targetUser.AbsUserID) != "" {
		absLogin = textfmt.Copyable(targetUser.Username)
	}
	info := fmt.Sprintf("📊 **用户档案查询结果**\n\n"+
		"👤 **群内昵称**: %s\n"+
		"🆔 **TG 绑定 ID**: `%d`\n"+
		"🎧 **ABS 登录名**: %s\n"+
		"🔑 **ABS 库 ID**: `%s`\n"+
		"🪪 **当前积分**: `%d`\n"+
		"🎖️ **系统角色**: %s\n"+
		"⏳ **到期时间**: %s\n"+
		"🛡️ **当前状态**: %s\n"+
		"──────────────\n"+
		"📿 **斗气境界**: %s\n"+
		"⏱ **闭关时长**: %s 小时 (失败: %s)",
		textfmt.TelegramNameMention(targetUser.TelegramID, targetUser.GroupDisplayLabel(), textfmt.TelegramNameMaxUTF16), targetUser.TelegramID, absLogin, textfmt.EscapeMarkdown(targetUser.AbsUserID),
		targetUser.Points, roleDisplay, expText, status,
		targetRealm, targetCultivationHoursText, targetTribulationFailsText)

	storage.WriteAuditLog(
		userID,
		"QUERY_USER_PROFILE",
		fmt.Sprintf("%d", targetUser.TelegramID),
		fmt.Sprintf("管理员查询用户档案：username=%s abs_user_id=%s", textfmt.FormatPlainValue(targetUser.Username), textfmt.FormatPlainValue(targetUser.AbsUserID)),
	)
	telegram.ReplyText(bot, chatID, info)
	telegram.ClearSession(userID)

}
