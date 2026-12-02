package telegram

import tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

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
	message := tgbotapi.NewMessage(chatID, text)
	message.ParseMode = "HTML"
	message.ReplyMarkup = markup
	sent, err := bot.Send(PrepareCopyable(message))
	return sent.MessageID, err
}
