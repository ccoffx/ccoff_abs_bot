package telegram

import (
	"log"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/textfmt"
)

// NewInlineKeyboardMarkup preserves an empty array when there are no rows.
// Telegram rejects inline_keyboard:null, including when clearing old buttons.
func NewInlineKeyboardMarkup(rows ...[]tgbotapi.InlineKeyboardButton) tgbotapi.InlineKeyboardMarkup {
	keyboard := make([][]tgbotapi.InlineKeyboardButton, len(rows))
	copy(keyboard, rows)
	return tgbotapi.InlineKeyboardMarkup{InlineKeyboard: keyboard}
}

func TreasureShopBackMarkup() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("返回聚宝斋", "shop:home"),
			tgbotapi.NewInlineKeyboardButtonData("返回主菜单", "menu:home"),
		),
	)
}

func EditMenuPanel(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup) {
	updateMenu(bot, chatID, messageID, text, markup, panelReceipt)
}

// RefreshMenuPanel lets a newer edit replace a queued navigation page.
// Transaction results and confirmation cards must not use this path.
func RefreshMenuPanel(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup) {
	updateMenu(bot, chatID, messageID, text, markup, panelNavigation)
}

func updateMenu(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup, mode panelMode) {
	if err := editPanel(bot, chatID, messageID, text, markup, mode); err != nil {
		log.Printf("编辑二级菜单失败: chat=%d message=%d err=%s", chatID, messageID, textfmt.FormatTelegramSendError(err))
	}
}
