package telegram

import (
	"log"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func IsUserInGroupFresh(bot *tgbotapi.BotAPI, userID int64, groupID int64) bool {
	if groupID == 0 {
		return true
	}

	member, err := bot.GetChatMember(tgbotapi.GetChatMemberConfig{
		ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
			ChatID: groupID,
			UserID: userID,
		},
	})
	if err != nil {
		log.Printf("⚠️ 实时群成员校验失败: user=%d group=%d err=%s", userID, groupID, textfmt.FormatTelegramSendError(err))
		return false
	}

	return member.Status == "member" ||
		member.Status == "creator" ||
		member.Status == "administrator" ||
		(member.Status == "restricted" && member.IsMember)
}

func IsMessageFromNoticeGroup(msg *tgbotapi.Message) bool {
	return config.AppConfig != nil &&
		config.AppConfig.NoticeGroupID != 0 &&
		msg != nil &&
		msg.Chat != nil &&
		msg.Chat.ID == config.AppConfig.NoticeGroupID
}

func RequireSuperAdmin(bot *tgbotapi.BotAPI, chatID int64, userID int64) bool {
	if !storage.IsSuperAdmin(userID) {
		ReplyText(bot, chatID, "❌ 权限不足：该操作仅限超级管理员。")
		return false
	}
	return true
}
