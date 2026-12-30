package game

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleSectContributionRank(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, weekly bool) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var myMember model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &myMember, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门，无法查看宗门贡献排行。", "宗门贡献排行")
		return
	}

	view, err := loadContributionPage(myMember.SectID, weekly, 1)
	if err != nil {
		telegram.ReplyText(bot, chatID, "宗门贡献排行读取失败，请稍后再试。")
		return
	}
	view.send(bot, chatID)
}

func loadContributionPage(sectID int64, weekly bool, page int) (boardPage, error) {
	var sect model.Sect
	if err := storage.DB.First(&sect, sectID).Error; err != nil {
		return boardPage{}, err
	}
	members, err := querySectContributionRankRows(storage.DB, sectID, weekly, 20)
	if err != nil {
		return boardPage{}, err
	}
	return formatSectContributionRank(sect, members, weekly, page), nil
}

func formatSectContributionRank(sect model.Sect, members []sectContributionRankRow, weekly bool, page int) boardPage {
	title, prefix := "总贡献排行", contributionPagePrefix
	if weekly {
		title, prefix = "本周贡献排行", weeklyPagePrefix
	}
	start, end, page, pages := boardWindow(len(members), page)
	members = members[start:end]
	header := fmt.Sprintf("🏆 <b>%s %s</b>%s\n\n", html.EscapeString(sect.Name), title, boardPageLabel(page, pages))
	if len(members) == 0 {
		header += "暂无贡献排行数据。"
	}
	names := storage.LoadGroupNames(storage.DB, members, func(m sectContributionRankRow) int64 { return m.UserID })
	rows := make([]textfmt.TelegramNameRow, len(members))
	for i, m := range members {
		value := m.TotalContribution
		if weekly {
			value = m.WeeklyContribution
		}
		role := sectRoleLabel(m.Role)
		rows[i] = textfmt.TelegramNameRow{Prefix: textfmt.RankPrefix(start + i + 1), UserID: m.UserID,
			Name:   textfmt.BoardName(names.Or(m.UserID, m.UserName), role+" · "+textfmt.Number(value)),
			Suffix: fmt.Sprintf("%s · <b>%s</b>\n", role, textfmt.Number(value))}
	}
	return boardPage{text: textfmt.FormatTelegramNamePageHTML(header, "", rows), page: page,
		markup: telegram.NumberedPages(fmt.Sprintf("%s%d:", prefix, sect.ID), page, pages)}
}

func querySectContributionRankRows(db *gorm.DB, sectID int64, weekly bool, limit int) ([]sectContributionRankRow, error) {
	if db == nil || sectID == 0 {
		return nil, fmt.Errorf("INVALID_SECT_RANK_QUERY")
	}
	if limit <= 0 {
		limit = 20
	}

	if weekly {
		var rows []sectContributionRankRow
		err := db.Table("sect_members").
			Select("user_id, user_name, role, joined_at, contribution, weekly_contribution, weekly_contribution AS total_contribution").
			Where("sect_id = ? AND deleted_at IS NULL", sectID).
			Order("weekly_contribution DESC, joined_at ASC, user_id ASC").
			Limit(limit).
			Scan(&rows).Error
		return rows, err
	}

	var rows []sectContributionRankRow
	err := db.Table("sect_members AS sm").
		Select(`
			sm.user_id,
			sm.user_name,
			sm.role,
			sm.joined_at,
			sm.contribution,
			sm.weekly_contribution,
			`+sectTotalContributionSelectExpr()+` AS total_contribution
		`).
		Joins(`LEFT JOIN sect_shop_contribution_totals AS ssp
			ON ssp.sect_id = sm.sect_id AND ssp.user_id = sm.user_id`).
		Where("sm.sect_id = ? AND sm.deleted_at IS NULL", sectID).
		Order("total_contribution DESC, sm.joined_at ASC, sm.user_id ASC").
		Limit(limit).
		Scan(&rows).Error
	return rows, err
}

func sectTotalContributionSelectExpr() string {
	return "sm.contribution + COALESCE(ssp.spent, 0)"
}

func HandleDonateSect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawAmount string) {
	userID := msg.From.ID

	amount, err := strconv.Atoi(strings.TrimSpace(rawAmount))
	if err != nil || amount <= 0 || amount > 100000 {
		telegram.ReplyTextToMessage(bot, msg, "捐献数量必须是 1-100000 的整数。\n示例：`捐献宗门 100`")
		return
	}

	var sectName string

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		var member model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &member, false); err != nil {
			return err
		}

		var sect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", member.SectID).
			First(&sect).Error; err != nil {
			return err
		}
		sectName = sect.Name

		if err := storage.ApplyPointDeltaInTx(
			tx,
			userID,
			-amount,
			"sect_donate",
			fmt.Sprintf("捐献宗门 %s %d 积分", sectPointDescriptionName(sect.Name), amount),
			"sect",
			fmt.Sprintf("%d", member.SectID),
		); err != nil {
			return err
		}

		fundRes := tx.Model(&model.Sect{}).
			Where("id = ?", member.SectID).
			UpdateColumn("funds", gorm.Expr("funds + ?", amount))
		if fundRes.Error != nil {
			return fundRes.Error
		}
		if fundRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_DONATE_FUNDS_UPDATE_MISSED")
		}

		contributionGain := amount

		memberRes := tx.Model(&model.SectMember{}).
			Where("id = ?", member.ID).
			Updates(map[string]interface{}{
				"contribution":        gorm.Expr("contribution + ?", contributionGain),
				"weekly_contribution": gorm.Expr("weekly_contribution + ?", contributionGain),
			})
		if memberRes.Error != nil {
			return memberRes.Error
		}
		if memberRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_DONATE_MEMBER_CONTRIBUTION_UPDATE_MISSED")
		}

		fundsAfter, err := readSectFundsInTx(tx, member.SectID)
		if err != nil {
			return err
		}

		if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       member.SectID,
			UserID:       userID,
			Delta:        contributionGain,
			Reason:       "宗门捐献",
			RefType:      "sect_donate",
			RefID:        time.Now().Format("20060102150405"),
			BalanceAfter: fundsAfter,
		}); err != nil {
			return err
		}

		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, storage.ErrNotInSect):
			telegram.ReplyTextToMessage(bot, msg, "你尚未加入宗门，无法捐献。")
		case errors.Is(err, storage.ErrPointsNotEnough):
			telegram.ReplyTextToMessage(bot, msg, "积分不足，无法完成宗门捐献。")
		default:
			log.Printf("⚠️ 宗门捐献失败: user=%d amount=%d err=%s", userID, amount, textfmt.FormatPlainError(err))
			telegram.ReplyTextToMessage(bot, msg, "宗门捐献失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyTextToMessage(bot, msg, fmt.Sprintf("已向宗门 **%s** 捐献 `%d` 积分。", textfmt.EscapeMarkdown(sectName), amount))
}
