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
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleSectSecretRealmStatus(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "状态", err)
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		replySectSecretRealmSectReadFailure(bot, chatID, userID, member.SectID, "状态", err)
		return
	}

	now := time.Now()
	event, realmErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, now)

	if errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		cfg := loadSectSecretRealmConfig()
		normalProfile, _ := cfg.Profile(SectSecretRealmProfileNormal)
		cost := getSectSecretRealmProfileCost(normalProfile, sect.Level)
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"🏯 **%s · 宗门秘境**\n\n"+
				"当前没有秘境记录。\n\n"+
				"普通秘境消耗：宗门资金 `%d`\n"+
				"普通秘境持续：`%d` 分钟\n\n"+
				"宗主或长老可发送：`开启宗门秘境` / `开启高阶宗门秘境`",
			textfmt.EscapeMarkdown(sect.Name),
			cost,
			normalProfile.DurationMinutes,
		))
		return
	}
	if realmErr != nil {
		log.Printf("⚠️ 宗门秘境状态读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(realmErr))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境状态暂时读取失败，请稍后重试。")
		return
	}
	if !canJoinSectSecretRealmAt(event, now) {
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"🏯 **%s · 宗门秘境**\n\n"+
				"当前没有可参加的宗门秘境。\n\n"+
				"宗主或长老可发送：`开启宗门秘境` / `开启高阶宗门秘境`\n"+
				"已结束秘境可发送：`宗门秘境排行` 查看最近一次榜单。",
			textfmt.EscapeMarkdown(sect.Name),
		))
		return
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境状态配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 秘境配置快照读取失败，请联系管理员处理。")
		return
	}

	statusText := "进行中"
	if event.Status == "settled" {
		statusText = "已结算"
	} else if event.Status == "settling" {
		statusText = "结算中"
	}

	timeText := ""
	if event.Status == "active" {
		remaining := int(time.Until(event.EndAt).Minutes())
		if remaining < 0 {
			remaining = 0
		}
		timeText = fmt.Sprintf("剩余时间：`%d` 分钟\n", remaining)
	}
	guardianText := ""
	if event.Status == "settled" || event.GuardianBonusPercent > 0 {
		guardianText = sectSecretRealmGuardianSummaryMarkdown(event)
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"🏯 **%s · 宗门秘境**\n\n"+
			"秘境：**%s**\n"+
			"状态：`%s`\n"+
			"%s"+
			"%s"+
			"档位：`%s`\n"+
			"秘境口径：原始听书增量按墙钟封顶，前 `%.1f` 小时全额计入，之后按 `%.0f%%` 计入。\n"+
			"参与人数：`%d`\n"+
			"累计新增净修为：`%.1f` 小时\n"+
			"累计积分奖励：`%d`\n"+
			"累计贡献奖励：`%d`\n"+
			"累计声望奖励：`%d`\n"+
			"累计掉落：`%d`\n\n"+
			"可用指令：`进入宗门秘境` / `宗门秘境排行`%s",
		textfmt.EscapeMarkdown(sect.Name),
		textfmt.EscapeMarkdown(event.Name),
		statusText,
		timeText,
		guardianText,
		textfmt.EscapeMarkdown(profile.Name),
		profile.PressureFullHours,
		profile.PressureAfterRate*100,
		event.ParticipantCount,
		event.TotalDeltaHours,
		event.TotalRewardPoints,
		event.TotalRewardContribution,
		event.TotalRewardPrestige,
		event.TotalRewardDrops,
		sectSecretRealmLiveRefreshNotice(event),
	))
}

func handleOpenSectSecretRealm(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, profileKey string, confirmed bool) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "开启", err)
		return
	}

	if !canOperateSectSecretRealm(member.Role) {
		telegram.ReplyText(bot, chatID, "❌ 只有宗主或长老可以开启宗门秘境。")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		replySectSecretRealmSectReadFailure(bot, chatID, userID, member.SectID, "开启", err)
		return
	}

	cfg, cfgErr := LoadSectSecretRealmConfigChecked()
	if cfgErr != nil {
		log.Printf("⚠️ 宗门秘境开启配置读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(cfgErr))
		telegram.ReplyText(bot, chatID, "❌ 宗门秘境配置暂时读取失败，请稍后重试。")
		return
	}
	profile, ok := cfg.Profile(profileKey)
	if !ok || !profile.Enabled {
		telegram.ReplyText(bot, chatID, "❌ 该秘境档位尚未开放。")
		return
	}
	if sect.Level < profile.MinSectLevel {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("❌ 开启%s需要宗门等级达到 `%d`。", textfmt.EscapeMarkdown(profile.Name), profile.MinSectLevel))
		return
	}

	cost := getSectSecretRealmProfileCost(profile, sect.Level)
	weeklyUsageText := ""
	if weeklyUsed, err := countSectSecretRealmWeeklyOpenTx(storage.DB, member.SectID, time.Now()); err == nil {
		weeklyUsageText = fmt.Sprintf("本周开启次数：`%d/%d`\n", weeklyUsed, sectSecretRealmWeeklyOpenLimit)
	}
	confirmCommand := "确认开启宗门秘境"
	switch profile.Key {
	case sectSecretRealmProfileHigh:
		confirmCommand = "确认开启高阶宗门秘境"
	case sectSecretRealmProfileLimited:
		confirmCommand = "确认开启限时宗门秘境"
	}

	if !confirmed {
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"⚠️ **开启宗门秘境确认**\n\n"+
				"宗门：**%s**\n"+
				"秘境：**%s**\n"+
				"档位：`%s`\n"+
				"持续时间：`%d` 分钟\n"+
				"消耗宗门资金：`%d`\n"+
				"当前宗门资金：`%d`\n"+
				"%s\n"+
				"参与境界门槛：%s\n"+
				"结算口径：只计 ABS 会话可证明发生在加入后、秘境结束前的听书时长，前 `%.1f` 小时全额计入；高境界道友有奖励加成，符合条件者可为全体护道。\n\n"+
				"确认开启请发送：`%s`",
			textfmt.EscapeMarkdown(sect.Name),
			textfmt.EscapeMarkdown(profile.Name),
			textfmt.EscapeMarkdown(profile.Key),
			profile.DurationMinutes,
			cost,
			sect.Funds,
			weeklyUsageText,
			sectSecretRealmRealmMarkdown(profile.MinMajorRealm, 0),
			profile.PressureFullHours,
			confirmCommand,
		))
		return
	}

	now := time.Now()
	var realmID string
	var sectName string
	var weeklyUsedAfter int64
	profileSnapshot := sectSecretRealmProfileSnapshot(profile)

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var txMember model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &txMember, false); err != nil {
			return err
		}

		if !canOperateSectSecretRealm(txMember.Role) {
			return storage.ErrSectNoPermission
		}

		var txSect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", txMember.SectID).
			First(&txSect).Error; err != nil {
			return err
		}
		touchRes := tx.Model(&model.Sect{}).
			Where("id = ?", txSect.ID).
			UpdateColumn("updated_at", gorm.Expr("updated_at"))
		if touchRes.Error != nil {
			return touchRes.Error
		}
		if touchRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_SECRET_REALM_SECT_TOUCH_MISSED")
		}

		if _, activeErr := getActiveSectSecretRealmTxChecked(tx, txMember.SectID, now); activeErr == nil {
			return storage.ErrSectSecretRealmAlreadyActive
		} else if !errors.Is(activeErr, storage.ErrSectSecretRealmNotActive) {
			return activeErr
		}
		if txSect.Level < profile.MinSectLevel {
			return storage.ErrSectNoPermission
		}
		weeklyUsed, err := countSectSecretRealmWeeklyOpenTx(tx, txMember.SectID, now)
		if err != nil {
			return err
		}
		if weeklyUsed >= sectSecretRealmWeeklyOpenLimit {
			return storage.ErrSectSecretRealmWeeklyLimit
		}
		txWeeklyUsedAfter := weeklyUsed + 1

		cost = getSectSecretRealmProfileCost(profile, txSect.Level)

		res := tx.Model(&model.Sect{}).
			Where("id = ? AND funds >= ?", txSect.ID, cost).
			UpdateColumn("funds", gorm.Expr("funds - ?", cost))

		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectFundsNotEnough
		}

		txRealmID := fmt.Sprintf("SR-%d-%s", txSect.ID, security.GenerateRandomCode(10))
		txSectName := txSect.Name

		event := model.SectSecretRealmEvent{
			Model:          gorm.Model{CreatedAt: now, UpdatedAt: now},
			RealmID:        txRealmID,
			SectID:         int64(txSect.ID),
			ChatID:         chatID,
			Name:           profile.Name,
			ProfileKey:     profile.Key,
			ProfileName:    profile.Name,
			ConfigSnapshot: profileSnapshot,
			Status:         "active",
			OpenedByID:     userID,
			OpenedByName:   textfmt.GetTelegramDisplayName(msg.From),
			StartAt:        now,
			EndAt:          now.Add(sectSecretRealmProfileDuration(profile)),
			FundsCost:      cost,
		}

		if event.ProfileKey == sectSecretRealmProfileHigh {
			if err := spiritfire.PrepareEvent(tx, "realm:"+event.RealmID, now, event.ChatID); err != nil {
				return err
			}
		}

		if err := createSectSecretRealmEventInTx(tx, &event); err != nil {
			return err
		}

		fundsAfter, err := readSectFundsInTx(tx, int64(txSect.ID))
		if err != nil {
			return err
		}

		if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       int64(txSect.ID),
			UserID:       userID,
			Delta:        -cost,
			Reason:       fmt.Sprintf("开启宗门秘境【%s】，消耗宗门资金 %d", sectSecretRealmPointDescriptionName(profile.Name), cost),
			RefType:      "sect_secret_realm_open",
			RefID:        txRealmID,
			BalanceAfter: fundsAfter,
		}); err != nil {
			return err
		}
		realmID = txRealmID
		sectName = txSectName
		weeklyUsedAfter = txWeeklyUsedAfter
		return nil
	})

	if err != nil {
		switch sectSecretRealmOpenErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "❌ 您当前没有加入宗门。")
		case "NO_PERMISSION":
			telegram.ReplyText(bot, chatID, "❌ 只有宗主或长老可以开启宗门秘境，且宗门等级需满足该档位要求。")
		case "REALM_ALREADY_ACTIVE":
			telegram.ReplyText(bot, chatID, "⚠️ 当前宗门已有进行中的秘境，请勿重复开启。")
		case "REALM_WEEKLY_LIMIT":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("⚠️ 本宗门本周秘境开启次数已达上限 `%d/%d`，普通、高阶和限时秘境合并计算，请下周再开。", sectSecretRealmWeeklyOpenLimit, sectSecretRealmWeeklyOpenLimit))
		case "FUNDS_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("❌ 宗门资金不足，开启秘境需要 `%d` 资金。", cost))
		default:
			log.Printf("❌ 开启宗门秘境失败: user=%d sect=%d err=%s", userID, member.SectID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 开启宗门秘境失败，请稍后重试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"🏯 **宗门秘境已开启！**\n\n"+
			"宗门：**%s**\n"+
			"秘境：**%s**\n"+
			"档位：`%s`\n"+
			"持续时间：`%d` 分钟\n"+
			"消耗宗门资金：`%d`\n\n"+
			"本周开启次数：`%d/%d`\n"+
			"秘境期间听书将按秘境专属口径结算，高境界道友可获得额外奖励并为全体护道。\n"+
			"宗门成员可发送：`进入宗门秘境`\n"+
			"秘境编号：`%s`",
		textfmt.EscapeMarkdown(sectName),
		textfmt.EscapeMarkdown(profile.Name),
		textfmt.EscapeMarkdown(profile.Key),
		profile.DurationMinutes,
		cost,
		weeklyUsedAfter,
		sectSecretRealmWeeklyOpenLimit,
		realmID,
	))

	if event, latestErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, time.Now()); latestErr == nil && event.RealmID == realmID {
		ensureSectSecretRealmLiveBoard(bot, event)
	} else if latestErr != nil && !errors.Is(latestErr, storage.ErrSectSecretRealmNotActive) {
		log.Printf("⚠️ 宗门秘境开启后活动重读失败: realm=%s sect=%d err=%s", textfmt.FormatPlainValue(realmID), member.SectID, textfmt.FormatPlainError(latestErr))
	}
}

func handleJoinSectSecretRealm(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", msg.From.ID).First(&member).Error; err != nil {
		replyActivityEntry(bot, msg, "❌ 宗门身份读取失败，请确认已加入宗门。")
		return
	}
	event, err := getActiveSectSecretRealmTxChecked(storage.DB, member.SectID, time.Now())
	if errors.Is(err, storage.ErrSectSecretRealmNotActive) {
		replyActivityEntry(bot, msg, "📜 当前宗门没有开放中的秘境。")
		return
	}
	if err != nil {
		replyActivityEntry(bot, msg, "❌ 秘境状态读取失败，请稍后重试。")
		return
	}
	var user model.User
	if err := storage.DB.Where("telegram_id = ?", msg.From.ID).First(&user).Error; err != nil {
		replyActivityEntry(bot, msg, "❌ 账号档案读取失败，请稍后重试。")
		return
	}
	var existing model.SectSecretRealmParticipant
	err = storage.DB.Where("realm_id = ? AND user_id = ?", event.RealmID, msg.From.ID).First(&existing).Error
	if err == nil {
		if existing.AbsUserID != user.AbsUserID {
			replyActivityEntry(bot, msg, "⚠️ 本次秘境已有参与记录，但账号绑定已变化，无法重新入场。请发送 `宗门秘境明细` 查看记录。")
			return
		}
		replyActivityEntry(bot, msg, activityEntryAlreadyJoinedText(activityEntryRealm))
		return
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		replyActivityEntry(bot, msg, "❌ 参与记录读取失败，请稍后重试。")
		return
	}
	usable, err := storage.UserHasUsableLocalAbsAccountAt(user, time.Now())
	if err != nil || !usable {
		replyActivityEntry(bot, msg, "❌ 进入秘境需要有效且未暂停的 ABS 听书账号。")
		return
	}
	submitActivityEntry(bot, msg, model.ActivityEntryRequest{Kind: activityEntryRealm, EventID: event.RealmID, UserID: msg.From.ID,
		AbsUserID: user.AbsUserID, SectID: member.SectID, MemberID: member.ID, DeadlineAt: event.EndAt})
}

func sectSecretRealmParticipantOnConflict() clause.OnConflict {
	// SQLite cannot match a partial unique index when conflict columns are named
	// without the index predicate, so use plain ON CONFLICT DO NOTHING.
	return clause.OnConflict{DoNothing: true}
}
