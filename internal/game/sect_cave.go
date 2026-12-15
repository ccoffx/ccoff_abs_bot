package game

import (
	"errors"
	"fmt"
	"log"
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

func sectCaveSectRetreatCost(level int) int {
	if level < 1 {
		level = 1
	}
	return sectCaveSectRetreatBaseCost + level*sectCaveSectRetreatLevelCost
}

func sectCaveRetreatEndText(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04")
}

func getActiveSectCaveRetreatTx(tx *gorm.DB, userID int64, now time.Time) (model.SectCaveRetreat, bool, error) {
	if tx == nil {
		tx = storage.DB
	}
	var retreat model.SectCaveRetreat
	err := tx.Where("user_id = ? AND status = ? AND start_at <= ? AND end_at > ?", userID, sectRetreatStatusActive, now, now).
		Order("end_at DESC").
		First(&retreat).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.SectCaveRetreat{}, false, nil
		}
		return model.SectCaveRetreat{}, false, err
	}
	return retreat, true, nil
}

func closeExpiredSectCaveRetreatsForUser(userID int64, now time.Time) error {
	if storage.DB == nil || userID == 0 {
		return nil
	}
	res := storage.DB.Model(&model.SectCaveRetreat{}).
		Where("user_id = ? AND status = ? AND end_at <= ?", userID, sectRetreatStatusActive, now).
		UpdateColumn("status", "expired")
	return res.Error
}

func handleSectCave(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门。", "宗门洞府")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门档案读取失败，请稍后再试。")
		return
	}

	now := time.Now()
	if err := closeExpiredSectCaveRetreatsForUser(userID, now); err != nil {
		log.Printf("sect cave expired retreat cleanup failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}

	unlockText := "未解锁"
	if member.CaveUnlockedAt != nil {
		unlockText = "已解锁"
	}
	retreatText := "无"
	if retreat, ok, err := getActiveSectCaveRetreatTx(storage.DB, userID, now); err != nil {
		log.Printf("sect cave active retreat read failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		retreatText = "读取失败"
	} else if ok {
		modeText := "个人闭关"
		if retreat.Mode == sectRetreatModeSect {
			modeText = "宗门闭关"
		}
		retreatText = fmt.Sprintf("%s，到 `%s` 结束", modeText, sectCaveRetreatEndText(retreat.EndAt))
	}

	sectRetreatCost := sectCaveSectRetreatCost(sect.Level)
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"**%s 洞府**\n\n"+
			"宗门等级：`%d`\n"+
			"洞府状态：`%s`\n"+
			"个人贡献：`%d`\n"+
			"个人声望：`%d`\n"+
			"宗门声望：`%d`\n"+
			"当前闭关：`%s`\n\n"+
			"解锁洞府：宗门 4 级，消耗个人贡献 `%d`。\n"+
			"个人闭关：消耗个人声望 `%d`，持续 `%d` 小时。\n"+
			"宗门闭关：消耗宗门声望 `%d`，持续 `%d` 小时。",
		textfmt.EscapeMarkdown(sect.Name),
		sect.Level,
		unlockText,
		member.Contribution,
		member.PersonalPrestige,
		sect.Prestige,
		textfmt.EscapeMarkdown(retreatText),
		sectCaveUnlockContributionCost,
		sectCavePersonalRetreatCost,
		sectCavePersonalRetreatHours,
		sectRetreatCost,
		sectCaveSectRetreatHours,
	))
}

func handleUnlockSectCave(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, confirmed bool) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门。", "解锁洞府")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门档案读取失败，请稍后再试。")
		return
	}
	if sect.Level < sectCaveUnlockLevel {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("洞府需要宗门达到 `%d` 级后开放。", sectCaveUnlockLevel))
		return
	}
	if member.CaveUnlockedAt != nil {
		telegram.ReplyText(bot, chatID, "你的洞府已经解锁。")
		return
	}
	if !confirmed {
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"解锁洞府将消耗 `%d` 个人贡献。\n当前贡献：`%d`\n确认无误请发送：`确认解锁洞府`",
			sectCaveUnlockContributionCost,
			member.Contribution,
		))
		return
	}

	var contributionAfter int
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var lockedMember model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &lockedMember, true); err != nil {
			return err
		}
		var lockedSect model.Sect
		if err := tx.Where("id = ?", lockedMember.SectID).First(&lockedSect).Error; err != nil {
			return err
		}
		if lockedSect.Level < sectCaveUnlockLevel {
			return storage.ErrSectCaveLocked
		}
		if lockedMember.CaveUnlockedAt != nil {
			return storage.ErrSectCaveAlreadyUnlocked
		}
		now := time.Now()
		res := tx.Model(&model.SectMember{}).
			Where("id = ? AND contribution >= ? AND cave_unlocked_at IS NULL", lockedMember.ID, sectCaveUnlockContributionCost).
			Updates(map[string]interface{}{
				"contribution":     gorm.Expr("contribution - ?", sectCaveUnlockContributionCost),
				"cave_unlocked_at": now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectContributionNotEnough
		}
		var readErr error
		contributionAfter, readErr = readSectMemberContributionInTx(tx, lockedMember.ID)
		return readErr
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "你尚未加入宗门。")
		case "SECT_CAVE_LOCKED":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("洞府需要宗门达到 `%d` 级后开放。", sectCaveUnlockLevel))
		case "SECT_CAVE_ALREADY_UNLOCKED":
			telegram.ReplyText(bot, chatID, "你的洞府已经解锁。")
		case "CONTRIBUTION_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("个人贡献不足，解锁洞府需要 `%d` 贡献。", sectCaveUnlockContributionCost))
		default:
			log.Printf("sect cave unlock failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "解锁洞府失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("洞府解锁成功。\n消耗贡献：`%d`\n剩余贡献：`%d`", sectCaveUnlockContributionCost, contributionAfter))
}

func handleStartPersonalSectCaveRetreat(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, confirmed bool) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门。", "个人闭关")
		return
	}
	if member.CaveUnlockedAt == nil {
		telegram.ReplyText(bot, chatID, "请先发送 `解锁洞府` 开启自己的洞府。")
		return
	}
	now := time.Now()
	if err := closeExpiredSectCaveRetreatsForUser(userID, now); err != nil {
		log.Printf("sect cave expired retreat cleanup failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}
	if retreat, ok, err := getActiveSectCaveRetreatTx(storage.DB, userID, now); err != nil {
		log.Printf("sect cave personal active retreat read failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "闭关状态读取失败，请稍后重试。")
		return
	} else if ok {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("你当前已经在闭关中，到 `%s` 结束，请发送 `洞府` 查看详情。", sectCaveRetreatEndText(retreat.EndAt)))
		return
	}
	if !confirmed {
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"个人闭关将消耗 `%d` 个人声望，持续 `%d` 小时。\n当前个人声望：`%d`\n按每日听书快照的增量计算，结束后最多两分钟完成采样。\n确认无误请发送：`确认闭关`",
			sectCavePersonalRetreatCost,
			sectCavePersonalRetreatHours,
			member.PersonalPrestige,
		))
		return
	}

	result := sectRetreatPreparations.Submit(fmt.Sprintf("retreat:user:%d", userID), func() {
		finishStartPersonalSectCaveRetreat(bot, msg, member)
	}, false)
	replyBackgroundSubmission(bot, chatID, result, "个人闭关准备")
}

func finishStartPersonalSectCaveRetreat(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, member model.SectMember) {
	userID, chatID := msg.From.ID, msg.Chat.ID
	if _, err := revalidateRetreatOperator(member, false); err != nil {
		telegram.ReplyTextToMessage(bot, msg, "❌ 宗门身份或洞府状态已变化，请重新提交闭关。")
		return
	}
	var user model.User
	if err := storage.DB.Select("abs_user_id").Where("telegram_id = ?", userID).First(&user).Error; err != nil {
		telegram.ReplyText(bot, chatID, "用户档案读取失败，请稍后再试。")
		return
	}
	absID := strings.TrimSpace(user.AbsUserID)
	sampledAt, err := refreshSectRetreatListeningBaseline(userID, absID, fmt.Sprintf("retreat:user:%d", userID))
	if err != nil {
		telegram.ReplyTextToMessage(bot, msg, "⏳ 听书基线刷新失败，本次未扣除声望，请稍后重试。")
		return
	}
	var endAt time.Time
	var personalPrestigeAfter int
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE sects SET id = id WHERE id = ?", member.SectID).Error; err != nil {
			return err
		}
		now := time.Now()
		var lockedMember model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &lockedMember, true); err != nil {
			return err
		}
		if lockedMember.ID != member.ID || lockedMember.SectID != member.SectID {
			return storage.ErrNotInSect
		}
		var currentUser model.User
		if err := tx.Select("abs_user_id").Where("telegram_id = ?", userID).First(&currentUser).Error; err != nil {
			return err
		}
		if lockedMember.CaveUnlockedAt == nil {
			return storage.ErrSectCaveLocked
		}
		if _, ok, err := getActiveSectCaveRetreatTx(tx, userID, now); err != nil {
			return err
		} else if ok {
			return storage.ErrSectRetreatActive
		}
		if strings.TrimSpace(currentUser.AbsUserID) != absID {
			return ErrListeningNotFresh
		}
		baseRawSeconds, snapshot, err := startSectRetreatListeningInTx(tx, userID, absID, sampledAt, now)
		if err != nil {
			return err
		}
		res := tx.Model(&model.SectMember{}).
			Where("id = ? AND personal_prestige >= ?", lockedMember.ID, sectCavePersonalRetreatCost).
			UpdateColumn("personal_prestige", gorm.Expr("personal_prestige - ?", sectCavePersonalRetreatCost))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectPersonalPrestigeNotEnough
		}

		endAt = now.Add(time.Duration(sectCavePersonalRetreatHours) * time.Hour)
		if err := createSectCaveRetreatInTx(tx, &model.SectCaveRetreat{
			SectID:                lockedMember.SectID,
			UserID:                userID,
			Mode:                  sectRetreatModePersonal,
			StartAt:               now,
			EndAt:                 endAt,
			BaseRawSeconds:        baseRawSeconds,
			ListeningSnapshotJSON: snapshot,
			ListeningFinalNextAt:  &endAt,
			PersonalPrestigeCost:  sectCavePersonalRetreatCost,
			StartedByID:           userID,
			StartedByName:         textfmt.GetTelegramDisplayName(msg.From),
			Status:                sectRetreatStatusActive,
		}); err != nil {
			return err
		}
		var after model.SectMember
		if err := tx.Select("personal_prestige").Where("id = ?", lockedMember.ID).First(&after).Error; err != nil {
			return err
		}
		personalPrestigeAfter = after.PersonalPrestige
		return nil
	})

	if err != nil {
		if errors.Is(err, ErrListeningNotFresh) {
			telegram.ReplyTextToMessage(bot, msg, "⏳ 听书基线已失效，本次未扣除声望，请重新提交闭关。")
			return
		}
		switch SectErrorCode(err) {
		case "PERSONAL_PRESTIGE_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("个人声望不足，闭关需要 `%d` 声望。", sectCavePersonalRetreatCost))
		case "SECT_RETREAT_ACTIVE":
			telegram.ReplyText(bot, chatID, "你当前已经在闭关中，请发送 `洞府` 查看详情，结束后可再次闭关。")
		case "NOT_IN_SECT":
			telegram.ReplyTextToMessage(bot, msg, "❌ 宗门身份已变化，请重新提交闭关。")
		case "SECT_CAVE_LOCKED":
			telegram.ReplyText(bot, chatID, "请先解锁洞府后再闭关。")
		default:
			log.Printf("sect cave personal retreat start failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "个人闭关失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyTextToMessage(bot, msg, fmt.Sprintf("个人闭关已开启。\n持续时长：`%d` 小时\n结束时间：`%s`\n消耗个人声望：`%d`\n剩余个人声望：`%d`", sectCavePersonalRetreatHours, sectCaveRetreatEndText(endAt), sectCavePersonalRetreatCost, personalPrestigeAfter))
}

func handleStartSectCaveRetreat(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, confirmed bool) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门。", "宗门闭关")
		return
	}
	if member.Role != SectRoleOwner && member.Role != SectRoleElder {
		telegram.ReplyText(bot, chatID, "只有宗主或长老可以开启宗门闭关。")
		return
	}
	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门档案读取失败，请稍后再试。")
		return
	}
	if sect.Level < sectCaveUnlockLevel {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("洞府需要宗门达到 `%d` 级后开放。", sectCaveUnlockLevel))
		return
	}
	cost := sectCaveSectRetreatCost(sect.Level)
	if !confirmed {
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"宗门闭关将消耗 `%d` 宗门声望，持续 `%d` 小时。\n当前宗门声望：`%d`\n确认无误请发送：`确认宗门闭关`",
			cost,
			sectCaveSectRetreatHours,
			sect.Prestige,
		))
		return
	}

	result := sectRetreatPreparations.Submit(fmt.Sprintf("retreat:sect:%d", member.SectID), func() {
		finishStartSectCaveRetreat(bot, msg, member)
	}, false)
	replyBackgroundSubmission(bot, chatID, result, "宗门闭关准备")
}

func finishStartSectCaveRetreat(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, member model.SectMember) {
	userID, chatID := msg.From.ID, msg.Chat.ID
	if _, err := revalidateRetreatOperator(member, true); err != nil {
		telegram.ReplyTextToMessage(bot, msg, "❌ 宗门身份或权限已变化，请重新提交宗门闭关。")
		return
	}
	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyTextToMessage(bot, msg, "❌ 宗门档案读取失败，请稍后重试。")
		return
	}
	cost := sectCaveSectRetreatCost(sect.Level)

	now := time.Now()
	type retreatTarget struct {
		model.SectMember
		AbsUserID string
		SampledAt time.Time
	}
	var targets []retreatTarget
	var members []model.SectMember
	if err := storage.DB.Where("sect_id = ? AND cave_unlocked_at IS NOT NULL", member.SectID).Find(&members).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门成员读取失败，请稍后再试。")
		return
	}
	for _, m := range members {
		if err := closeExpiredSectCaveRetreatsForUser(m.UserID, now); err != nil {
			log.Printf("sect cave expired retreat cleanup failed: user=%d err=%s", m.UserID, textfmt.FormatPlainError(err))
			continue
		}
		if _, active, err := getActiveSectCaveRetreatTx(storage.DB, m.UserID, now); err != nil {
			log.Printf("sect cave member active retreat read failed: user=%d err=%s", m.UserID, textfmt.FormatPlainError(err))
			continue
		} else if active {
			continue
		}
		var user model.User
		if err := storage.DB.Select("abs_user_id").Where("telegram_id = ?", m.UserID).First(&user).Error; err != nil {
			continue
		}
		if absID := strings.TrimSpace(user.AbsUserID); absID != "" {
			targets = append(targets, retreatTarget{SectMember: m, AbsUserID: absID})
		}
	}
	if len(targets) == 0 {
		telegram.ReplyText(bot, chatID, "当前没有可进入宗门闭关的成员。")
		return
	}

	group := fmt.Sprintf("retreat:sect:%d", member.SectID)
	preparationErrs := runListeningSyncBatch(len(targets), func(i int) error {
		target := &targets[i]
		var err error
		target.SampledAt, err = refreshSectRetreatListeningBaseline(target.UserID, target.AbsUserID, group)
		return err
	})

	var endAt time.Time
	var sectPrestigeAfter int
	startedCount := 0
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE sects SET id = id WHERE id = ?", member.SectID).Error; err != nil {
			return err
		}
		now = time.Now()
		var lockedOperator model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &lockedOperator, true); err != nil {
			return err
		}
		if lockedOperator.Role != SectRoleOwner && lockedOperator.Role != SectRoleElder {
			return storage.ErrSectNoPermission
		}
		if lockedOperator.ID != member.ID || lockedOperator.SectID != member.SectID {
			return storage.ErrSectNoPermission
		}
		var lockedSect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", lockedOperator.SectID).
			First(&lockedSect).Error; err != nil {
			return err
		}
		if lockedSect.Level < sectCaveUnlockLevel {
			return storage.ErrSectCaveLocked
		}
		cost = sectCaveSectRetreatCost(lockedSect.Level)
		if lockedSect.Prestige < cost {
			return storage.ErrSectPrestigeNotEnough
		}

		res := tx.Model(&model.Sect{}).
			Where("id = ? AND prestige >= ?", lockedSect.ID, cost).
			UpdateColumn("prestige", gorm.Expr("prestige - ?", cost))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectPrestigeNotEnough
		}

		endAt = now.Add(time.Duration(sectCaveSectRetreatHours) * time.Hour)
		for i, target := range targets {
			// Only the original, still eligible membership may enter the retreat.
			var currentMember model.SectMember
			if err := tx.Where("id = ? AND sect_id = ? AND user_id = ? AND cave_unlocked_at IS NOT NULL",
				target.ID, lockedOperator.SectID, target.UserID).First(&currentMember).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return err
			}
			var currentUser model.User
			if err := tx.Select("abs_user_id").Where("telegram_id = ?", target.UserID).First(&currentUser).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return err
			}
			if strings.TrimSpace(currentUser.AbsUserID) != target.AbsUserID {
				continue
			}
			if _, active, err := getActiveSectCaveRetreatTx(tx, target.UserID, now); err != nil {
				return err
			} else if active {
				continue
			}
			if preparationErrs[i] != nil {
				return errors.Join(ErrListeningNotFresh, preparationErrs[i])
			}
			base, snapshot, err := startSectRetreatListeningInTx(tx, target.UserID, target.AbsUserID, target.SampledAt, now)
			if err != nil {
				return err
			}
			if err := createSectCaveRetreatInTx(tx, &model.SectCaveRetreat{
				SectID:                lockedOperator.SectID,
				UserID:                target.UserID,
				Mode:                  sectRetreatModeSect,
				StartAt:               now,
				EndAt:                 endAt,
				BaseRawSeconds:        base,
				ListeningSnapshotJSON: snapshot,
				ListeningFinalNextAt:  &endAt,
				SectPrestigeCost:      cost,
				StartedByID:           userID,
				StartedByName:         textfmt.GetTelegramDisplayName(msg.From),
				Status:                sectRetreatStatusActive,
			}); err != nil {
				return err
			}
			startedCount++
		}
		if startedCount == 0 {
			return storage.ErrSectRetreatNoEligibleMembers
		}

		var readErr error
		sectPrestigeAfter, readErr = readSectPrestigeInTx(tx, lockedOperator.SectID)
		if readErr != nil {
			return readErr
		}
		if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       lockedOperator.SectID,
			UserID:       userID,
			Delta:        -cost,
			Reason:       fmt.Sprintf("宗门闭关消耗，覆盖 %d 名成员", startedCount),
			RefType:      "sect_cave_retreat",
			RefID:        fmt.Sprintf("%s:%d", SectDayKey(now), now.UnixNano()),
			BalanceAfter: sectPrestigeAfter,
		}); err != nil {
			return err
		}
		return nil
	})

	if err != nil {
		if errors.Is(err, ErrListeningNotFresh) {
			telegram.ReplyTextToMessage(bot, msg, "⏳ 有成员的听书基线刷新失败或已失效，本次未扣除声望，请稍后重试。")
			return
		}
		switch SectErrorCode(err) {
		case "NO_PERMISSION":
			telegram.ReplyText(bot, chatID, "只有宗主或长老可以开启宗门闭关。")
		case "SECT_CAVE_LOCKED":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("洞府需要宗门达到 `%d` 级后开放。", sectCaveUnlockLevel))
		case "PRESTIGE_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("宗门声望不足，开启宗门闭关需要 `%d` 声望。", cost))
		case "SECT_RETREAT_NO_ELIGIBLE_MEMBERS":
			telegram.ReplyText(bot, chatID, "当前没有可进入宗门闭关的成员。")
		default:
			log.Printf("sect cave sect retreat start failed: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "宗门闭关开启失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyTextToMessage(bot, msg, fmt.Sprintf("宗门闭关已开启。\n覆盖成员：`%d`\n持续时长：`%d` 小时\n结束时间：`%s`\n消耗宗门声望：`%d`\n剩余宗门声望：`%d`", startedCount, sectCaveSectRetreatHours, sectCaveRetreatEndText(endAt), cost, sectPrestigeAfter))
}
