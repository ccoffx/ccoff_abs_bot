package game

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func StartGardenMaturityNotifier(bot *tgbotapi.BotAPI) {
	go func() {
		notifyGardenMaturePlantings(bot, time.Now())

		ticker := time.NewTicker(gardenMaturityNoticeInterval)
		defer ticker.Stop()
		for now := range ticker.C {
			notifyGardenMaturePlantings(bot, now)
		}
	}()

	log.Println("✅ 药园成熟提醒调度器已启动：每分钟巡检成熟灵田")
}

func notifyGardenMaturePlantings(bot *tgbotapi.BotAPI, now time.Time) {
	if bot == nil || storage.DB == nil {
		return
	}

	var plantings []model.GardenPlanting
	if err := storage.DB.
		Where("status = ? AND mature_notified_at IS NULL AND matures_at <= ?", gardenStatusGrowing, now).
		Order("matures_at ASC, id ASC").
		Limit(gardenMaturityNoticeBatchSize).
		Find(&plantings).Error; err != nil {
		log.Printf("⚠️ 查询药园成熟提醒失败: err=%s", textfmt.FormatPlainError(err))
		return
	}
	if len(plantings) == 0 {
		return
	}

	claimedByUser := make(map[int64][]model.GardenPlanting)
	for _, planting := range plantings {
		claimed, err := claimGardenMaturityNotice(planting.ID, now)
		if err != nil {
			log.Printf("⚠️ 标记药园成熟提醒失败: planting=%d user=%d err=%s", planting.ID, planting.UserID, textfmt.FormatPlainError(err))
			continue
		}
		if !claimed {
			continue
		}
		claimedByUser[planting.UserID] = append(claimedByUser[planting.UserID], planting)
	}

	for userID, rows := range claimedByUser {
		if err := sendGardenMaturityNotice(bot, userID, rows); err != nil {
			log.Printf("⚠️ 药园成熟提醒私聊失败: user=%d count=%d err=%s", userID, len(rows), textfmt.FormatTelegramSendError(err))
		}
	}
}

func claimGardenMaturityNotice(plantingID uint, now time.Time) (bool, error) {
	res := storage.DB.Model(&model.GardenPlanting{}).
		Where("id = ? AND status = ? AND mature_notified_at IS NULL AND matures_at <= ?", plantingID, gardenStatusGrowing, now).
		Update("mature_notified_at", now)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

func sendGardenMaturityNotice(bot *tgbotapi.BotAPI, userID int64, plantings []model.GardenPlanting) error {
	msg := tgbotapi.NewMessage(userID, gardenMaturityNoticeText(plantings))
	msg.ParseMode = "Markdown"
	msg.ReplyMarkup = gardenMaturityNoticeMarkup()
	_, err := bot.Send(telegram.PrepareCopyable(msg))
	return err
}

func gardenMaturityNoticeText(plantings []model.GardenPlanting) string {
	rows := append([]model.GardenPlanting(nil), plantings...)
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].PlotNo == rows[j].PlotNo {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].PlotNo < rows[j].PlotNo
	})

	var b strings.Builder
	b.WriteString("🌾 **【灵田成熟提醒】**\n\n")
	if len(rows) == 1 {
		p := rows[0]
		b.WriteString(fmt.Sprintf("`%d` 号灵田的 %s 已成熟。\n", p.PlotNo, textfmt.InventoryItemMarkdownName(p.HerbName)))
	} else {
		b.WriteString("以下灵田药草已成熟：\n")
		for _, p := range rows {
			b.WriteString(fmt.Sprintf("- `%d` 号灵田：%s\n", p.PlotNo, textfmt.InventoryItemMarkdownName(p.HerbName)))
		}
	}
	b.WriteString("\n可进入 `药园` 的灵田管理收获。")
	return b.String()
}

func gardenMaturityNoticeMarkup() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("前往灵田", "garden:fields"),
		),
	)
}

func sendGardenScreen(bot *tgbotapi.BotAPI, chatID int64, text string, markup tgbotapi.InlineKeyboardMarkup) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "Markdown"
	msg.ReplyMarkup = markup
	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("发送药园菜单失败: chat=%d err=%s", chatID, textfmt.FormatTelegramSendError(err))
	}
}

func editGardenScreen(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup) {
	if err := tryEditGardenScreen(bot, chatID, messageID, text, markup); err != nil {
		log.Printf("编辑药园菜单失败: chat=%d message=%d err=%s", chatID, messageID, textfmt.FormatTelegramSendError(err))
	}
}

func tryEditGardenScreen(bot *tgbotapi.BotAPI, chatID int64, messageID int, text string, markup tgbotapi.InlineKeyboardMarkup) error {
	edit := tgbotapi.NewEditMessageText(chatID, messageID, text)
	edit.ParseMode = "Markdown"
	edit.ReplyMarkup = &markup
	_, err := bot.Send(telegram.PrepareCopyable(edit))
	if telegram.IsTelegramMessageNotModifiedError(err) {
		return nil
	}
	return err
}

func gardenBackHomeMarkup() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("返回药园", "garden:home"),
		),
	)
}
