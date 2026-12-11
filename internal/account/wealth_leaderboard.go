package account

import (
	"fmt"
	"log"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/rankings"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	wealthLeaderboardCallbackPrefix = "wealth_page:"
	wealthLeaderboardLimit          = 50
	wealthLeaderboardPageSize       = 30
)

func IsWealthLeaderboardCommand(text string) bool {
	return strings.Contains(text, "财富榜") || strings.Contains(text, "积分榜")
}

func HandleWealthLeaderboardCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	if msg == nil || msg.Chat == nil {
		return
	}

	users, totalUsers, page, err := loadWealthLeaderboardPage(1)
	if err != nil {
		log.Printf("⚠️ 财富榜读取失败: chat=%d page=%d err=%s", msg.Chat.ID, 1, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, msg.Chat.ID, "❌ 获取积分排行榜失败，请稍后重试。")
		return
	}
	if totalUsers == 0 {
		telegram.ReplyText(bot, msg.Chat.ID, "🫙 当前全服还没有任何平民玩家拥有积分记录。")
		return
	}

	markup := wealthLeaderboardPageMarkup(page, wealthLeaderboardTotalPages(totalUsers))
	out := telegram.NewHTMLMessage(msg.Chat.ID, formatWealthLeaderboardPage(users, totalUsers, page))
	out.ReplyMarkup = markup
	if _, err := telegram.SendAutoDelete(bot, out); err != nil {
		log.Printf("⚠️ 财富榜发送失败: chat=%d page=%d err=%s", msg.Chat.ID, page, textfmt.FormatTelegramSendError(err))
	}
}

func HandleWealthLeaderboardCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if cb == nil || cb.From == nil || !strings.HasPrefix(cb.Data, wealthLeaderboardCallbackPrefix) {
		return false
	}
	if cb.Message == nil || cb.Message.Chat == nil {
		telegram.AnswerCallback(bot, cb.ID, "财富榜已失效，请重新发送“财富榜”。")
		return true
	}

	pageText := strings.TrimPrefix(cb.Data, wealthLeaderboardCallbackPrefix)
	page, err := strconv.Atoi(pageText)
	if err != nil || page < 1 {
		telegram.AnswerCallback(bot, cb.ID, "页码无效")
		return true
	}

	users, totalUsers, actualPage, err := loadWealthLeaderboardPage(page)
	if err != nil {
		log.Printf("⚠️ 财富榜分页读取失败: chat=%d message=%d user=%d page=%d err=%s", cb.Message.Chat.ID, cb.Message.MessageID, cb.From.ID, page, textfmt.FormatPlainError(err))
		telegram.AnswerCallback(bot, cb.ID, "财富榜读取失败")
		return true
	}
	if totalUsers == 0 {
		telegram.AnswerCallback(bot, cb.ID, "暂无财富榜")
		return true
	}

	markup := wealthLeaderboardPageMarkup(actualPage, wealthLeaderboardTotalPages(totalUsers))
	edit := tgbotapi.NewEditMessageText(cb.Message.Chat.ID, cb.Message.MessageID, formatWealthLeaderboardPage(users, totalUsers, actualPage))
	edit.ParseMode = tgbotapi.ModeHTML
	edit.ReplyMarkup = &markup
	if _, err := bot.Send(telegram.PrepareCopyable(edit)); err != nil {
		if telegram.IsTelegramMessageNotModifiedError(err) {
			telegram.AnswerCallback(bot, cb.ID, fmt.Sprintf("第 %d 页", actualPage))
			return true
		}
		log.Printf("⚠️ 财富榜分页消息编辑失败: chat=%d message=%d user=%d page=%d err=%s", cb.Message.Chat.ID, cb.Message.MessageID, cb.From.ID, actualPage, textfmt.FormatTelegramSendError(err))
		telegram.AnswerCallback(bot, cb.ID, "分页刷新失败")
		return true
	}

	telegram.AnswerCallback(bot, cb.ID, fmt.Sprintf("第 %d 页", actualPage))
	return true
}

func loadWealthLeaderboardPage(page int) ([]model.User, int, int, error) {
	if page < 1 {
		page = 1
	}

	query := wealthLeaderboardBaseQuery()
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, page, err
	}

	totalUsers := int(total)
	if totalUsers > wealthLeaderboardLimit {
		totalUsers = wealthLeaderboardLimit
	}
	totalPages := wealthLeaderboardTotalPages(totalUsers)
	if page > totalPages {
		page = totalPages
	}

	offset := (page - 1) * wealthLeaderboardPageSize
	limit := wealthLeaderboardPageSize
	if remaining := wealthLeaderboardLimit - offset; remaining < limit {
		limit = remaining
	}
	if limit < 0 {
		limit = 0
	}

	var users []model.User
	if limit > 0 {
		if err := rankings.Wealth(storage.DB).
			Limit(limit).
			Offset(offset).
			Find(&users).Error; err != nil {
			return nil, totalUsers, page, err
		}
	}

	return users, totalUsers, page, nil
}

func wealthLeaderboardBaseQuery() *gorm.DB {
	return rankings.WealthBase(storage.DB)
}

func wealthLeaderboardTotalPages(totalUsers int) int {
	if totalUsers <= 0 {
		return 1
	}
	pages := (totalUsers + wealthLeaderboardPageSize - 1) / wealthLeaderboardPageSize
	if pages < 1 {
		return 1
	}
	return pages
}

func formatWealthLeaderboardPage(users []model.User, totalUsers int, page int) string {
	totalPages := wealthLeaderboardTotalPages(totalUsers)
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	startRank := (page-1)*wealthLeaderboardPageSize + 1

	header := fmt.Sprintf("🏆 <b>全服积分财富榜 Top %d</b>\n页码：<code>%d/%d</code>\n\n", wealthLeaderboardLimit, page, totalPages)
	footer := "\n💡 <i>提示：每天点击【📆 每日签到】或参与群内抢红包可快速积攒财富！</i>"
	rows := make([]textfmt.TelegramNameRow, len(users))
	for i, u := range users {
		rank := startRank + i
		medal := "▪️"
		if rank == 1 {
			medal = "🥇"
		} else if rank == 2 {
			medal = "🥈"
		} else if rank == 3 {
			medal = "🥉"
		}
		prefix := fmt.Sprintf("%s 第%d名 ", medal, rank)
		suffix := fmt.Sprintf(" : <code>%d</code> 积分\n", u.Points)
		rows[i] = textfmt.TelegramNameRow{Prefix: prefix, UserID: u.TelegramID, Name: u.GroupDisplayLabel(), Suffix: suffix}
	}
	if len(users) == 0 {
		header += "暂无道友上榜。\n"
	}
	return textfmt.FormatTelegramNamePageHTML(header, footer, rows)
}

func wealthLeaderboardPageMarkup(page int, totalPages int) tgbotapi.InlineKeyboardMarkup {
	if totalPages <= 1 {
		return telegram.NewInlineKeyboardMarkup()
	}
	row := make([]tgbotapi.InlineKeyboardButton, 0, 2)
	if page > 1 {
		row = append(row, tgbotapi.NewInlineKeyboardButtonData("上一页", fmt.Sprintf("%s%d", wealthLeaderboardCallbackPrefix, page-1)))
	}
	if page < totalPages {
		row = append(row, tgbotapi.NewInlineKeyboardButtonData("下一页", fmt.Sprintf("%s%d", wealthLeaderboardCallbackPrefix, page+1)))
	}
	return tgbotapi.NewInlineKeyboardMarkup(row)
}
