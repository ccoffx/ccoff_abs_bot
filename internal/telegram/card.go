package telegram

import (
	"log"

	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func NewHTMLMessage(chatID int64, text string) tgbotapi.MessageConfig {
	message := tgbotapi.NewMessage(chatID, text)
	message.ParseMode = tgbotapi.ModeHTML
	return message
}

func ReplyHTML(bot *tgbotapi.BotAPI, chatID int64, text string) {
	if _, err := SendAutoDelete(bot, NewHTMLMessage(chatID, text)); err != nil {
		log.Printf("发送 Telegram 消息失败: chat=%d err=%s", chatID, textfmt.FormatTelegramSendError(err))
	}
}

func ShowHTMLCard(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup) (int, error) {
	if messageID != 0 {
		edit := tgbotapi.NewEditMessageText(chatID, messageID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := bot.Send(PrepareCopyable(edit)); err == nil || IsTelegramMessageNotModifiedError(err) {
			return messageID, nil
		} else if !IsTelegramMessageUnavailableForEdit(err) {
			return 0, err
		}
	}
	message := NewHTMLMessage(chatID, text)
	message.ReplyMarkup = markup
	sent, err := bot.Send(PrepareCopyable(message))
	return sent.MessageID, err
}
