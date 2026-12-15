package game

import (
	"fmt"
	"log"
	"strconv"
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

func handleUpgradeSect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var newLevel int
	var fundsCost int
	var prestigeNeed int
	var sectName string
	var sectID uint

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var member model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &member, false); err != nil {
			return err
		}

		if !canUpgradeSectAsset(member.Role) {
			return storage.ErrSectOnlyOwner
		}

		var sect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", member.SectID).
			First(&sect).Error; err != nil {
			return err
		}

		if sect.Level >= sectMaxLevel {
			return storage.ErrSectMaxLevel
		}

		fundsCost, prestigeNeed = getSectUpgradeRequirement(sect.Level)
		if sect.Funds < fundsCost {
			return storage.ErrSectFundsNotEnough
		}
		if sect.Prestige < prestigeNeed {
			return storage.ErrSectPrestigeNotEnough
		}

		newLevel = sect.Level + 1
		sectName = sect.Name
		sectID = sect.ID

		res := tx.Model(&model.Sect{}).
			Where("id = ? AND funds >= ? AND prestige >= ?", sect.ID, fundsCost, prestigeNeed).
			Updates(map[string]interface{}{
				"level":    newLevel,
				"funds":    gorm.Expr("funds - ?", fundsCost),
				"prestige": gorm.Expr("prestige - ?", prestigeNeed),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectResourceNotEnough
		}
		return nil
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "道友尚未加入宗门，无法升级宗门。")
		case "ONLY_OWNER":
			telegram.ReplyText(bot, chatID, "只有宗主或长老可以升级宗门。")
		case "MAX_LEVEL":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("宗门已达最高等级 `%d`。", sectMaxLevel))
		case "FUNDS_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("宗门资金不足，升级需要 `%d` 灵石。", fundsCost))
		case "PRESTIGE_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("宗门声望不足，升级需要 `%d` 声望。", prestigeNeed))
		case "RESOURCE_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, "宗门资源已变化，请稍后重试。")
		default:
			log.Printf("宗门升级失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "宗门升级失败，请稍后再试。")
		}
		return
	}

	var upgradedSect model.Sect
	maxMembersText := "读取失败"
	if err := storage.DB.Where("id = ?", sectID).First(&upgradedSect).Error; err != nil {
		log.Printf("宗门升级后成员上限读取失败: sect=%d user=%d err=%s", sectID, userID, textfmt.FormatPlainError(err))
	} else {
		maxMembers, err := getSectMaxMembersWithTechTxChecked(storage.DB, upgradedSect)
		if err != nil {
			log.Printf("宗门升级后成员上限科技读取失败: sect=%d user=%d err=%s", sectID, userID, textfmt.FormatPlainError(err))
		} else {
			maxMembersText = strconv.Itoa(maxMembers)
		}
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"宗门 **%s** 升级成功。\n\n当前等级：`%d`\n消耗资金：`%d`\n成员上限：`%s` 人",
		textfmt.EscapeMarkdown(sectName),
		newLevel,
		fundsCost,
		maxMembersText,
	))
}

func handleAppointSectRole(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawTargetID string, targetRole string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	targetID, err := parseSectTargetUserID(rawTargetID)
	if err != nil {
		telegram.ReplyText(bot, chatID, "目标用户 ID 格式不正确。\n示例："+textfmt.Copyable("任命长老 123456789"))
		return
	}

	if targetID == userID {
		telegram.ReplyText(bot, chatID, "不能任命自己，请指定本宗门其他成员。")
		return
	}

	var targetName string

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		var operator model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &operator, false); err != nil {
			return err
		}

		if operator.Role != SectRoleOwner {
			return storage.ErrSectOnlyOwner
		}

		var target model.SectMember
		if err := loadTargetSectMemberByUserInTx(tx, targetID, operator.SectID, &target); err != nil {
			return err
		}

		if target.Role == SectRoleOwner {
			return storage.ErrSectCannotAppointOwner
		}

		targetName = target.UserName

		if target.Role == targetRole {
			return nil
		}

		res := tx.Model(&model.SectMember{}).
			Where("id = ? AND role = ?", target.ID, target.Role).
			Update("role", targetRole)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SECT_APPOINT_ROLE_UPDATE_MISSED")
		}
		return nil
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "你尚未加入宗门。")
		case "ONLY_OWNER":
			telegram.ReplyText(bot, chatID, "只有宗主可以任命职位。")
		case "TARGET_NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "目标用户不在本宗门。")
		case "CANNOT_APPOINT_OWNER":
			telegram.ReplyText(bot, chatID, "不能通过任命命令修改宗主职位。")
		default:
			log.Printf("⚠️ 宗门职位任命失败: operator=%d target=%d role=%s err=%s", userID, targetID, textfmt.FormatPlainValue(targetRole), textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "宗门职位任命失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"已将 %s 任命为 `%s`。",
		textfmt.TelegramNameMention(targetID, storage.GroupNameIn(storage.DB, targetID, targetName), textfmt.TelegramNameMaxUTF16),
		getSectRoleText(targetRole),
	))
}

func handleExitSect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var sectName string

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var member model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &member, false); err != nil {
			return err
		}

		if member.Role == SectRoleOwner {
			return storage.ErrSectOnlyOwner
		}

		var sect model.Sect
		if err := tx.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
			return err
		}
		sectName = sect.Name

		deleteRes := tx.Unscoped().
			Where("id = ? AND user_id = ? AND role <> ?", member.ID, userID, SectRoleOwner).
			Delete(&model.SectMember{})
		if deleteRes.Error != nil {
			return deleteRes.Error
		}
		if deleteRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_MEMBER_DELETE_MISSED")
		}

		res := tx.Model(&model.Sect{}).
			Where("id = ? AND member_count > 0", member.SectID).
			UpdateColumn("member_count", gorm.Expr("member_count - 1"))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SECT_MEMBER_COUNT_CHANGED")
		}
		return nil
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "你尚未加入宗门。")
		case "ONLY_OWNER":
			telegram.ReplyText(bot, chatID, "宗主不能直接退出宗门，请先转让宗主或解散相关事务后再操作。")
		default:
			log.Printf("exit sect failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "退出宗门失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("你已退出宗门 `%s`。", textfmt.EscapeMarkdown(sectName)))
}

func handleKickSectMember(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawTargetID string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	targetID, err := parseSectTargetUserID(rawTargetID)
	if err != nil {
		telegram.ReplyText(bot, chatID, "目标用户 ID 格式错误。\n示例：`踢出宗门 123456789`")
		return
	}

	if targetID == userID {
		telegram.ReplyText(bot, chatID, "不能将自己踢出宗门。")
		return
	}

	var targetName string

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		var operator model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &operator, false); err != nil {
			return err
		}

		var target model.SectMember
		if err := loadTargetSectMemberByUserInTx(tx, targetID, operator.SectID, &target); err != nil {
			return err
		}

		if !canManageSectMember(operator.Role, target.Role) {
			return storage.ErrSectNoPermission
		}

		targetName = target.UserName

		deleteRes := tx.Unscoped().
			Where("id = ? AND user_id = ? AND sect_id = ? AND role = ?", target.ID, targetID, operator.SectID, target.Role).
			Where("EXISTS (SELECT 1 FROM sect_members op WHERE op.id = ? AND op.user_id = ? AND op.sect_id = ? AND op.role = ? AND op.deleted_at IS NULL)", operator.ID, userID, operator.SectID, operator.Role).
			Delete(&model.SectMember{})
		if deleteRes.Error != nil {
			return deleteRes.Error
		}
		if deleteRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_MEMBER_DELETE_MISSED")
		}

		res := tx.Model(&model.Sect{}).
			Where("id = ? AND member_count > 0", operator.SectID).
			UpdateColumn("member_count", gorm.Expr("member_count - 1"))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SECT_MEMBER_COUNT_CHANGED")
		}
		return nil
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "你尚未加入宗门，无法踢出成员。")
		case "TARGET_NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "目标成员不在你的宗门中。")
		case "NO_PERMISSION":
			telegram.ReplyText(bot, chatID, "只有宗主或长老可以踢出普通成员。")
		default:
			log.Printf("⚠️ 宗门踢出成员失败: operator=%d target=%d err=%s", userID, targetID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "踢出宗门成员失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("已将 %s 踢出宗门。", textfmt.TelegramNameMention(targetID, storage.GroupNameIn(storage.DB, targetID, targetName), textfmt.TelegramNameMaxUTF16)))
}

func handleTransferSectOwner(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawTargetID string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	targetID, err := parseSectTargetUserID(rawTargetID)
	if err != nil {
		telegram.ReplyText(bot, chatID, "目标用户 ID 格式错误。\n示例：`转让宗主 123456789`")
		return
	}

	if targetID == userID {
		telegram.ReplyText(bot, chatID, "不能将宗主之位转让给自己。")
		return
	}

	var sectName string
	var targetName string

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		var owner model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &owner, false); err != nil {
			return err
		}

		if owner.Role != SectRoleOwner {
			return storage.ErrSectOnlyOwner
		}

		var target model.SectMember
		if err := loadTargetSectMemberByUserInTx(tx, targetID, owner.SectID, &target); err != nil {
			return err
		}

		var sect model.Sect
		if err := tx.Where("id = ?", owner.SectID).First(&sect).Error; err != nil {
			return err
		}

		sectName = sect.Name
		targetName = target.UserName

		ownerRes := tx.Model(&model.SectMember{}).
			Where("id = ? AND role = ?", owner.ID, SectRoleOwner).
			Update("role", sectRoleMember)
		if ownerRes.Error != nil {
			return ownerRes.Error
		}
		if ownerRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_TRANSFER_OWNER_ROLE_UPDATE_MISSED")
		}

		targetRes := tx.Model(&model.SectMember{}).
			Where("id = ? AND role = ?", target.ID, target.Role).
			Update("role", SectRoleOwner)
		if targetRes.Error != nil {
			return targetRes.Error
		}
		if targetRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_TRANSFER_TARGET_ROLE_UPDATE_MISSED")
		}

		sectRes := tx.Model(&model.Sect{}).
			Where("id = ?", sect.ID).
			Updates(map[string]interface{}{
				"owner_id":   target.UserID,
				"owner_name": target.UserName,
			})
		if sectRes.Error != nil {
			return sectRes.Error
		}
		if sectRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_TRANSFER_SECT_OWNER_UPDATE_MISSED")
		}
		now := time.Now()
		if err := sectbonus.Schedule(tx, userID, false, now); err != nil {
			return err
		}
		return sectbonus.Schedule(tx, targetID, true, now)
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "你尚未加入宗门，无法转让宗主。")
		case "ONLY_OWNER":
			telegram.ReplyText(bot, chatID, "只有宗主可以转让宗主之位。")
		case "TARGET_NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "目标成员不在你的宗门中。")
		default:
			log.Printf("⚠️ 宗门宗主转让失败: owner=%d target=%d err=%s", userID, targetID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "宗主转让失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"宗门 **%s** 已转让给 %s。\n👑 宗主修炼加成将于次日切换，已获得的修为保留。",
		textfmt.EscapeMarkdown(sectName),
		textfmt.TelegramNameMention(targetID, storage.GroupNameIn(storage.DB, targetID, targetName), textfmt.TelegramNameMaxUTF16),
	))
}
