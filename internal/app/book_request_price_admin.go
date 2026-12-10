package app

import (
	"fmt"
	"log"
	"strconv"
	"strings"

	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	bookRequestPriceCommand      = "求书价格"
	bookRequestPriceMenuKey      = "book_price"
	bookRequestPriceMenuCallback = adminMenuCallbackPrefix + "cmd:" + bookRequestPriceMenuKey
	bookRequestPriceInputStep    = "WAITING_SET_BOOK_REQUEST_PRICE"
	bookRequestPricePrompt       = "当前求书价格为每条 "
	bookRequestPriceStale        = "这条求书价格设置提示已失效。请发送“求书价格”打开最新提示。"
)

func isBookRequestPriceReply(bot *tgbotapi.BotAPI, reply *tgbotapi.Message) bool {
	return reply != nil && reply.From != nil && reply.From.ID == bot.Self.ID && strings.HasPrefix(reply.Text, bookRequestPricePrompt)
}

func isCurrentBookRequestPriceReply(bot *tgbotapi.BotAPI, reply *tgbotapi.Message, session *telegram.SessionState) bool {
	return session != nil && session.GetStep() == bookRequestPriceInputStep &&
		reply != nil && reply.From != nil && reply.From.ID == bot.Self.ID && strconv.Itoa(reply.MessageID) == session.GetTemp("book_price_prompt_id")
}

func handleBookRequestPriceAdminMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) bool {
	isCommand := text == bookRequestPriceCommand
	awaitingPrice := session.GetStep() == bookRequestPriceInputStep
	if !isCommand && !awaitingPrice {
		return false
	}
	userID, chatID := msg.From.ID, msg.Chat.ID
	if !msg.Chat.IsPrivate() || chatID != userID {
		if !isCommand {
			return false
		}
		telegram.SendPlainText(bot, chatID, "请在 Bot 私聊中设置求书价格。")
		return true
	}
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		if awaitingPrice {
			telegram.ClearSession(userID)
		}
		return true
	}
	if isCommand {
		price, err := books.BookRequestPrice(storage.DB)
		if err != nil {
			log.Printf("⚠️ 求书价格读取失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, chatID, "❌ 求书价格暂时读取失败，请稍后重试。")
			return true
		}
		prompt := tgbotapi.NewMessage(chatID, fmt.Sprintf("%s%d 积分。\n\n请回复这条消息并输入新的非负整数价格，0 表示免费。发送“取消”退出。", bookRequestPricePrompt, price))
		prompt.ReplyMarkup = tgbotapi.ForceReply{ForceReply: true}
		sent, err := telegram.SendAutoDelete(bot, prompt)
		if err != nil {
			log.Printf("⚠️ 求书价格设置提示发送失败: actor=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
			telegram.SendPlainText(bot, chatID, "❌ 求书价格设置提示发送失败，请重新发送“求书价格”。")
			return true
		}
		telegram.ClearSession(userID)
		session = telegram.GetSession(userID)
		session.SetTemp("book_price_prompt_id", strconv.Itoa(sent.MessageID))
		session.SetStep(bookRequestPriceInputStep)
		return true
	}

	price, err := strconv.Atoi(text)
	reply := msg.ReplyToMessage
	if reply == nil {
		if err == nil {
			telegram.SendPlainText(bot, chatID, "请直接回复最新的求书价格设置提示。")
			return true
		}
		return false
	}
	if !isCurrentBookRequestPriceReply(bot, reply, session) {
		return false
	}
	if err != nil || price < 0 {
		telegram.SendPlainText(bot, chatID, "❌ 请输入非负整数，0 表示免费。")
		return true
	}
	if _, err := setConfigIntWithAudit(userID, books.BookRequestPriceKey, price, books.BookRequestDefaultPrice, "SET_BOOK_REQUEST_PRICE", "求书价格", storage.AutomaticAdminReason); err != nil {
		log.Printf("⚠️ 求书价格保存失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "❌ 保存失败，请重新发送价格重试。")
		return true
	}
	telegram.ClearSession(userID)
	telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 已保存。所有用户每条求书统一为 %d 积分。", price))
	return true
}
