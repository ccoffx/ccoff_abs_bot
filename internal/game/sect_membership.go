package game

import (
	"errors"
	"fmt"
	"log"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/sectbonus"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleCreateSect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawName string) {
	chatID := msg.Chat.ID

	name, ok := validateSectName(rawName)
	if !ok {
		telegram.ReplyText(bot, chatID, sectNameInvalidText)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"确认创建宗门 **%s** 将消耗 `%d` 积分。\n\n%s\n\n确认无误请发送：`确认创建宗门 %s`",
		textfmt.EscapeMarkdown(name),
		sectCreateCost,
		SectOwnerCultivationPerkText,
		name,
	))
}

func handleConfirmCreateSect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawName string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	name, ok := validateSectName(rawName)
	if !ok {
		telegram.ReplyText(bot, chatID, sectNameInvalidText)
		return
	}

	userName := getTelegramNameForSect(msg.From)

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var existing model.SectMember
		if err := tx.Where("user_id = ?", userID).First(&existing).Error; err == nil {
			return storage.ErrAlreadyInSect
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		var user model.User
		if err := tx.Where("telegram_id = ?", userID).First(&user).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrUserNotFound
			}
			return err
		}

		sect := model.Sect{
			Name:        name,
			Level:       1,
			Prestige:    0,
			Funds:       0,
			MemberCount: 1,
			OwnerID:     userID,
			OwnerName:   userName,
		}
		if err := createSectInTx(tx, &sect); err != nil {
			return err
		}

		if err := storage.ApplyPointDeltaInTx(
			tx,
			userID,
			-sectCreateCost,
			"sect_create",
			fmt.Sprintf("创建宗门 %s，消耗 %d 积分", sectPointDescriptionName(name), sectCreateCost),
			"sect",
			fmt.Sprintf("%d", sect.ID),
		); err != nil {
			return err
		}

		member := model.SectMember{
			SectID:   int64(sect.ID),
			UserID:   userID,
			UserName: userName,
			Role:     SectRoleOwner,
			JoinedAt: time.Now(),
		}
		if err := createSectMemberInTx(tx, &member); err != nil {
			return err
		}

		return sectbonus.Schedule(tx, userID, true, time.Now())
	})

	if err != nil {
		switch {
		case errors.Is(err, storage.ErrAlreadyInSect):
			telegram.ReplyText(bot, chatID, "你当前已经加入过宗门，请发送 `我的宗门` 查看详情。")
		case errors.Is(err, storage.ErrUserNotFound):
			telegram.ReplyText(bot, chatID, "未找到你的本地档案，请先完成注册。")
		case errors.Is(err, storage.ErrPointsNotEnough):
			telegram.ReplyText(bot, chatID, fmt.Sprintf("积分不足，创建宗门需要 `%d` 积分。", sectCreateCost))
		case errors.Is(err, storage.ErrSectNameExists):
			telegram.ReplyText(bot, chatID, "该宗门名已存在，请换一个名字。")
		default:
			log.Printf("create sect failed: user=%d name=%s err=%s", userID, textfmt.FormatPlainValue(name), textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "创建宗门失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"宗门 **%s** 创建成功。\n\n消耗积分：`%d`\n成员上限：`%d` 人\n\n%s",
		textfmt.EscapeMarkdown(name),
		sectCreateCost,
		sectInitialMaxUsers,
		SectOwnerCultivationPerkText,
	))
}

func handleRenameSect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawName string) {
	chatID := msg.Chat.ID

	name, ok := validateSectName(rawName)
	if !ok {
		telegram.ReplyText(bot, chatID, sectNameInvalidText)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"宗门改名将消耗 `%d` 宗门资金。\n\n新名称：`%s`\n确认请发送：`确认宗门改名 %s`",
		sectRenameCost,
		textfmt.EscapeMarkdown(name),
		name,
	))
}

func handleConfirmRenameSect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawName string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	newName, ok := validateSectName(rawName)
	if !ok {
		telegram.ReplyText(bot, chatID, sectNameInvalidText)
		return
	}

	var oldName string
	var fundsAfter int

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var member model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &member, false); err != nil {
			return err
		}

		if !canUpgradeSectAsset(member.Role) {
			return storage.ErrSectNoPermission
		}

		var sect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", member.SectID).
			First(&sect).Error; err != nil {
			return err
		}

		if sect.Name == newName {
			return storage.ErrSectSameName
		}
		if sect.Funds < sectRenameCost {
			return storage.ErrSectFundsNotEnough
		}

		oldName = sect.Name
		fundsAfter = sect.Funds - sectRenameCost

		res := tx.Model(&model.Sect{}).
			Where("id = ? AND funds >= ?", sect.ID, sectRenameCost).
			Updates(map[string]interface{}{
				"name":  newName,
				"funds": gorm.Expr("funds - ?", sectRenameCost),
			})
		if res.Error != nil {
			if storage.IsUniqueConstraintError(res.Error) {
				return storage.ErrSectNameExists
			}
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectFundsNotEnough
		}

		return createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       member.SectID,
			UserID:       userID,
			Delta:        -sectRenameCost,
			Reason:       fmt.Sprintf("宗门改名 %s -> %s，消耗资金 %d", sectPointDescriptionName(oldName), sectPointDescriptionName(newName), sectRenameCost),
			RefType:      "sect_rename",
			RefID:        time.Now().Format("20060102150405"),
			BalanceAfter: fundsAfter,
		})
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "你尚未加入宗门。")
		case "NO_PERMISSION":
			telegram.ReplyText(bot, chatID, "只有宗主或长老可以修改宗门名称。")
		case "SAME_NAME":
			telegram.ReplyText(bot, chatID, "新名称与当前名称相同。")
		case "FUNDS_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("宗门资金不足，改名需要 `%d` 资金。", sectRenameCost))
		case "SECT_NAME_EXISTS":
			telegram.ReplyText(bot, chatID, "该宗门名已存在，请换一个名字。")
		default:
			log.Printf("rename sect failed: user=%d new_name=%s err=%s", userID, textfmt.FormatPlainValue(newName), textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "宗门改名失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"宗门改名成功。\n\n旧名称：`%s`\n新名称：`%s`\n消耗资金：`%d`\n剩余资金：`%d`",
		textfmt.EscapeMarkdown(oldName),
		textfmt.EscapeMarkdown(newName),
		sectRenameCost,
		fundsAfter,
	))
}

func handleJoinSect(bot *tgbotapi.BotAPI, message *tgbotapi.Message, args string) {

	name, ok := validateSectName(args)
	if !ok {
		telegram.ReplyTextToMessage(bot, message, sectNameInvalidText)
		return
	}

	telegram.ReplyTextToMessage(bot, message, fmt.Sprintf(
		"加入宗门 **%s** 将消耗 `%d` 积分，加入后会增加等额个人贡献。\n\n确认请发送：`确认加入宗门 %s`",
		textfmt.EscapeMarkdown(name),
		sectJoinCost,
		name,
	))
}

func handleConfirmJoinSect(bot *tgbotapi.BotAPI, message *tgbotapi.Message, args string) {
	userID := message.From.ID
	userName := textfmt.GetTelegramDisplayName(message.From)

	name, ok := validateSectName(args)
	if !ok {
		telegram.ReplyTextToMessage(bot, message, sectNameInvalidText)
		return
	}

	var joinedSectName string

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var existingMember model.SectMember
		err := tx.Where("user_id = ?", userID).First(&existingMember).Error
		if err == nil {
			return storage.ErrAlreadyInSect
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		var sect model.Sect
		if err := tx.Where("name = ?", name).First(&sect).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrSectNotFound
			}
			return err
		}

		maxMembers, err := getSectMaxMembersWithTechTxChecked(tx, sect)
		if err != nil {
			return err
		}
		if sect.MemberCount >= maxMembers {
			return storage.ErrSectFull
		}

		if err := storage.ApplyPointDeltaInTx(
			tx,
			userID,
			-sectJoinCost,
			"sect_join",
			fmt.Sprintf("加入宗门 %s，消耗 %d 积分", sectPointDescriptionName(sect.Name), sectJoinCost),
			"sect",
			fmt.Sprintf("%d", sect.ID),
		); err != nil {
			return err
		}

		member := model.SectMember{
			SectID:             int64(sect.ID),
			UserID:             userID,
			UserName:           userName,
			Role:               sectRoleMember,
			Contribution:       sectJoinCost,
			WeeklyContribution: sectJoinCost,
			JoinedAt:           time.Now(),
		}
		if err := createSectMemberInTx(tx, &member); err != nil {
			return err
		}

		sectUpdateRes := tx.Model(&model.Sect{}).
			Where("id = ? AND member_count < ?", sect.ID, maxMembers).
			Updates(map[string]interface{}{
				"funds":        gorm.Expr("funds + ?", sectJoinCost),
				"member_count": gorm.Expr("member_count + ?", 1),
			})
		if sectUpdateRes.Error != nil {
			return sectUpdateRes.Error
		}
		if sectUpdateRes.RowsAffected == 0 {
			return storage.ErrSectFull
		}

		fundsAfter, err := readSectFundsInTx(tx, int64(sect.ID))
		if err != nil {
			return err
		}

		if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       int64(sect.ID),
			UserID:       userID,
			Delta:        sectJoinCost,
			Reason:       "加入宗门",
			RefType:      "sect_join",
			RefID:        fmt.Sprintf("%d", time.Now().UnixNano()),
			BalanceAfter: fundsAfter,
		}); err != nil {
			return err
		}

		joinedSectName = sect.Name
		return nil
	})

	if err != nil {
		switch {
		case errors.Is(err, storage.ErrAlreadyInSect):
			telegram.ReplyTextToMessage(bot, message, "你当前已经加入过宗门，请发送 `我的宗门` 查看详情。")
		case errors.Is(err, storage.ErrSectNotFound):
			telegram.ReplyTextToMessage(bot, message, "未找到该宗门。")
		case errors.Is(err, storage.ErrSectFull):
			telegram.ReplyTextToMessage(bot, message, "该宗门已达到招募上限，可加入其他宗门，或发送「创建宗门 宗门名」自立门户。")
		case errors.Is(err, storage.ErrPointsNotEnough):
			telegram.ReplyTextToMessage(bot, message, fmt.Sprintf("积分不足，加入宗门需要 `%d` 积分。", sectJoinCost))
		default:
			log.Printf("join sect failed: user=%d sect=%s err=%s", userID, textfmt.FormatPlainValue(name), textfmt.FormatPlainError(err))
			telegram.ReplyTextToMessage(bot, message, "加入宗门失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyTextToMessage(bot, message, fmt.Sprintf("已加入宗门 **%s**。\n\n消耗积分：`%d`\n个人贡献：`+%d`", textfmt.EscapeMarkdown(joinedSectName), sectJoinCost, sectJoinCost))
}
