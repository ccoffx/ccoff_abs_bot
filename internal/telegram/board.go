package telegram

import (
	"strconv"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func NumberedPages(prefix string, page int, totalPages int) tgbotapi.InlineKeyboardMarkup {
	if totalPages <= 1 {
		return NewInlineKeyboardMarkup()
	}
	row := make([]tgbotapi.InlineKeyboardButton, 0, totalPages)
	for target := 1; target <= totalPages; target++ {
		label := strconv.Itoa(target)
		if target == page {
			label = "· " + label + " ·"
		}
		row = append(row, tgbotapi.NewInlineKeyboardButtonData(label, prefix+strconv.Itoa(target)))
	}
	return tgbotapi.NewInlineKeyboardMarkup(row)
}
