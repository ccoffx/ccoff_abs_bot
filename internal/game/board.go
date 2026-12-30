package game

import (
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

const boardPageSize = 10

func boardWindow(count, page int) (start, end, actual, pages int) {
	pages = max(1, (count+boardPageSize-1)/boardPageSize)
	actual = max(1, min(page, pages))
	start = (actual - 1) * boardPageSize
	end = min(start+boardPageSize, count)
	return
}

func boardPageLabel(page, pages int) string {
	if pages <= 1 {
		return ""
	}
	return fmt.Sprintf(" · 第 %d/%d 页", page, pages)
}

type boardPage struct {
	text   string
	page   int
	markup tgbotapi.InlineKeyboardMarkup
}

func (p boardPage) send(bot *tgbotapi.BotAPI, chatID int64) {
	msg := telegram.NewHTMLMessage(chatID, p.text)
	msg.ReplyMarkup = p.markup
	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("榜单发送失败: chat=%d err=%s", chatID, textfmt.FormatTelegramSendError(err))
	}
}

func (p boardPage) edit(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) {
	edit := tgbotapi.NewEditMessageText(cb.Message.Chat.ID, cb.Message.MessageID, p.text)
	edit.ParseMode = tgbotapi.ModeHTML
	edit.ReplyMarkup = &p.markup
	if _, err := bot.Send(telegram.PrepareCopyable(edit)); err != nil && !telegram.IsTelegramMessageNotModifiedError(err) {
		log.Printf("榜单分页失败: chat=%d err=%s", cb.Message.Chat.ID, textfmt.FormatTelegramSendError(err))
		telegram.AnswerCallback(bot, cb.ID, "分页刷新失败")
		return
	}
	telegram.AnswerCallback(bot, cb.ID, fmt.Sprintf("第 %d 页", p.page))
}

// Batch only the visible players. Missing membership is different from a failed lookup.
type boardSects map[int64]string

func (s boardSects) label(id int64) string {
	if s == nil {
		return ""
	}
	if name := s[id]; name != "" {
		return name
	}
	return textfmt.SectLabel("", false)
}

func boardSectLabels[T any](rows []T, id func(T) int64) boardSects {
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		if uid := id(r); uid > 0 {
			ids = append(ids, uid)
		}
	}
	result := make(boardSects, len(ids))
	if len(ids) == 0 {
		return result
	}
	var labels []struct {
		UserID, OwnerID int64
		Name            string
	}
	if err := storage.DB.Model(&model.SectMember{}).
		Select("sect_members.user_id, sects.owner_id, sects.name").
		Joins("JOIN sects ON sects.id = sect_members.sect_id AND sects.deleted_at IS NULL").
		Where("sect_members.user_id IN ?", ids).Scan(&labels).Error; err != nil {
		log.Printf("宗门名称查询失败: %s", textfmt.FormatPlainError(err))
		return nil
	}
	for _, label := range labels {
		result[label.UserID] = textfmt.SectLabel(label.Name, label.OwnerID == label.UserID)
	}
	return result
}

func UserSectLabel(id int64) string {
	return boardSectLabels([]int64{id}, func(i int64) int64 { return i }).label(id)
}

func rankPlayerHTML(rank int, id int64, name, label string) string {
	return textfmt.RankPrefix(rank) + textfmt.TelegramNameHTML(id, textfmt.BoardName(name, label)) + html.EscapeString(label)
}

type rankBonus struct {
	UserID                               int64
	SpiritFireHours, SectOwnerBonusHours float64
}

func appliedBonuses(tx *gorm.DB, ids []int64) (map[int64]rankBonus, error) {
	var bonuses []rankBonus
	if err := tx.Model(&model.DailyListeningStat{}).
		Select("user_id, SUM(spirit_fire_hours) AS spirit_fire_hours, SUM(sect_owner_bonus_hours) AS sect_owner_bonus_hours").
		Where("user_id IN ? AND day_key <= ?", ids, SectDayKey(time.Now())).
		Where("cultivation_applied AND applied_eligible").
		Group("user_id").Scan(&bonuses).Error; err != nil {
		return nil, err
	}
	byUser := make(map[int64]rankBonus, len(bonuses))
	for _, bonus := range bonuses {
		byUser[bonus.UserID] = bonus
	}
	return byUser, nil
}

func bonusText(fire, owner float64) string {
	var parts []string
	for _, part := range []struct {
		label string
		hours float64
	}{{"异火", fire}, {"宗主", owner}} {
		if part.hours <= 0 {
			continue
		}
		value := fmt.Sprintf("+%.3f", part.hours)
		if part.hours < 0.001 {
			value = "<0.001"
		}
		parts = append(parts, part.label+" "+value)
	}
	return strings.Join(parts, "、")
}

func (b rankBonus) line() string {
	if text := bonusText(b.SpiritFireHours, b.SectOwnerBonusHours); text != "" {
		return "\n  └ 苦修含" + text
	}
	return ""
}

func PersonalBonusLine(id int64) string {
	bonuses, err := appliedBonuses(storage.DB, []int64{id})
	if err != nil {
		log.Printf("累计修为加成读取失败: %s", textfmt.FormatPlainError(err))
		return "\n  └ 累计加成暂不可用"
	}
	return bonuses[id].line()
}

// DailyCultivationBreakdown is plain text for an already settled day.
// BaseCultivationHours already includes any cave retreat.
func DailyCultivationBreakdown(s model.DailyListeningStat) string {
	if bonus := bonusText(s.SpiritFireHours, s.SectOwnerBonusHours); bonus != "" {
		return fmt.Sprintf("\n  ├ 基础 %.3f\n  └ %s", s.BaseCultivationHours, bonus)
	}
	return ""
}
