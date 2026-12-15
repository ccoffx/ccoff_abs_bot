package game

import (
	"errors"
	"fmt"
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

func handleSectTasks(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门，无法查看宗门任务。", "宗门任务")
		return
	}

	if !canUpgradeSectAsset(member.Role) {
		telegram.ReplyText(bot, chatID, "❌ 宗门任务仅宗主与长老可用。\n若需查询个人任务完成情况，请发送：`我的宗门任务`")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门档案读取失败，请稍后再试。")
		return
	}

	now := time.Now()
	dayKey := SectDayKey(now)

	sectDailyTaskRewardContributionText := "读取失败"
	sectDailyTaskRewardPrestigeText := "读取失败"
	sectDailyTaskRewardContribution, sectDailyTaskRewardPrestige, rewardReadErr := getSectDailyTaskRewardsTxChecked(storage.DB, member.SectID)
	if rewardReadErr != nil {
		log.Printf("宗门任务页每日奖励读取失败: user=%d sect=%d err=%s", userID, member.SectID, textfmt.FormatPlainError(rewardReadErr))
	} else {
		sectDailyTaskRewardContributionText = strconv.Itoa(sectDailyTaskRewardContribution)
		sectDailyTaskRewardPrestigeText = strconv.Itoa(sectDailyTaskRewardPrestige)
	}

	todayClaimCountText := "读取失败"
	todayClaimCount, claimCountErr := countSectDailyTaskClaimsForDay(member.SectID, dayKey)
	if claimCountErr != nil {
		log.Printf("宗门每日任务领取统计读取失败: sect=%d day=%s err=%s", member.SectID, textfmt.FormatPlainValue(dayKey), textfmt.FormatPlainError(claimCountErr))
	} else {
		todayClaimCountText = strconv.FormatInt(todayClaimCount, 10)
	}

	memberCountText := "读取失败"
	if sect.MemberCount < 0 {
		log.Printf("宗门成员数异常: sect=%d member_count=%d", member.SectID, sect.MemberCount)
	} else {
		memberCountText = strconv.Itoa(sect.MemberCount)
	}

	weeklyStats, statsErr := querySectWeeklyTaskStats(member.SectID, now)
	if statsErr != nil {
		log.Printf("宗门周目标统计状态暂不可用: sect=%d err=%s", member.SectID, textfmt.FormatPlainError(statsErr))
	}
	weeklyReward := sectWeeklyTaskReward{}
	if statsErr == nil {
		weeklyReward = calculateSectWeeklyTaskReward(weeklyStats.SignCount, weeklyStats.ListenHours, weeklyStats.TaskClaimCount)
	}
	weeklySettled := false
	var settlementErr error
	if statsErr == nil {
		weeklySettled, settlementErr = sectWeeklySettlementExists(member.SectID, weeklyStats.WeekKey)
	}
	if settlementErr != nil {
		log.Printf("宗门周目标结算状态读取失败: sect=%d week=%s err=%s", member.SectID, textfmt.FormatPlainValue(weeklyStats.WeekKey), textfmt.FormatPlainError(settlementErr))
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("**%s 宗门任务（整体）**\n\n", textfmt.EscapeMarkdown(sect.Name)))
	b.WriteString("本页仅展示宗门整体完成情况，不展示个人任务明细。\n")
	b.WriteString("道友个人任务请发送：`我的宗门任务`\n\n")

	b.WriteString(fmt.Sprintf(
		"今日个人任务领取：`%s/%s`\n每日奖励：个人贡献 +%s，本周贡献 +%s，宗门声望 +%s。\n\n",
		todayClaimCountText,
		memberCountText,
		sectDailyTaskRewardContributionText,
		sectDailyTaskRewardContributionText,
		sectDailyTaskRewardPrestigeText,
	))

	b.WriteString("周目标：\n")
	if statsErr != nil {
		b.WriteString("宗门周目标统计状态暂不可用，请稍后重试。\n")
	} else {
		b.WriteString(fmt.Sprintf("1. 签到：`%d/%d`%s\n", weeklyStats.SignCount, SectWeeklySignTarget, formatSectWeeklyTaskExcessText(float64(weeklyStats.SignCount), float64(SectWeeklySignTarget))))
		b.WriteString(fmt.Sprintf("2. 听书：`%.1f/%d` 小时%s\n", weeklyStats.ListenHours, SectWeeklyListenHourTarget, formatSectWeeklyTaskExcessText(weeklyStats.ListenHours, float64(SectWeeklyListenHourTarget))))
		b.WriteString(fmt.Sprintf("3. 个人任务：`%d/%d`%s\n\n", weeklyStats.TaskClaimCount, SectWeeklyTaskTarget, formatSectWeeklyTaskExcessText(float64(weeklyStats.TaskClaimCount), float64(SectWeeklyTaskTarget))))
		if weeklySettled {
			b.WriteString(fmt.Sprintf("周目标已结算：`%d/3`。\n", weeklyReward.AchievedCount))
		} else if settlementErr != nil {
			b.WriteString(fmt.Sprintf("本周结算状态暂不可用，当前达成：`%d/3`。\n", weeklyReward.AchievedCount))
		} else if weeklyReward.AchievedCount > 0 {
			b.WriteString(fmt.Sprintf("当前可结算：达成 `%d/3`，资金 +%d，声望 +%d，超额 %d%%。\n", weeklyReward.AchievedCount, weeklyReward.Funds, weeklyReward.Prestige, weeklyReward.ExcessPercentTotal))
			b.WriteString("可发送 `结算宗门周目标` 手动补结算。\n")
		} else {
			b.WriteString(fmt.Sprintf("当前达成：`%d/3`，暂不可结算。\n", weeklyReward.AchievedCount))
		}
	}
	b.WriteString("\n统计口径按北京时间计算。")

	b.WriteString("\n统计使用已保存数据，由后台更新；领取奖励时仍会校验数据有效性。")
	telegram.ReplyText(bot, chatID, b.String())
}

func handleMySectTasks(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门，无法查看个人宗门任务。", "我的宗门任务")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门档案读取失败，请稍后再试。")
		return
	}

	now := time.Now()
	dayKey := SectDayKey(now)

	tasks, tasksErr := getSectDailyTaskStatuses(userID, member.SectID, now)
	if tasksErr != nil {
		log.Printf("查询宗门每日任务状态失败: user=%d sect=%d err=%s", userID, member.SectID, textfmt.FormatPlainError(tasksErr))
	}
	completedTaskCount := countCompletedSectDailyTasks(tasks)
	sectDailyTaskRewardContributionText := "读取失败"
	sectDailyTaskRewardPrestigeText := "读取失败"
	sectDailyTaskRewardContribution, sectDailyTaskRewardPrestige, rewardReadErr := getSectDailyTaskRewardsTxChecked(storage.DB, member.SectID)
	if rewardReadErr != nil {
		log.Printf("个人宗门任务页每日奖励读取失败: user=%d sect=%d err=%s", userID, member.SectID, textfmt.FormatPlainError(rewardReadErr))
	} else {
		sectDailyTaskRewardContributionText = strconv.Itoa(sectDailyTaskRewardContribution)
		sectDailyTaskRewardPrestigeText = strconv.Itoa(sectDailyTaskRewardPrestige)
	}
	claimedToday, claimErr := sectClaimExistsForDay(dayKey, userID)
	if claimErr != nil {
		log.Printf("宗门每日任务领取状态读取失败: user=%d day=%s err=%s", userID, textfmt.FormatPlainValue(dayKey), textfmt.FormatPlainError(claimErr))
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("**%s 我的宗门任务**\n\n", textfmt.EscapeMarkdown(sect.Name)))

	rewardStatus := "状态暂不可用"
	if tasksErr == nil {
		b.WriteString("个人每日任务：\n")
		for i, task := range tasks {
			b.WriteString(fmt.Sprintf("%d. %s：%s\n", i+1, task.Name, task.ProgressText))
		}
		rewardStatus = fmt.Sprintf("%d/%d", completedTaskCount, len(tasks))
		if completedTaskCount >= len(tasks) {
			rewardStatus = "可领取"
		}
		if claimedToday {
			rewardStatus = "已领取"
		} else if claimErr != nil {
			rewardStatus = "状态暂不可用"
		}
	} else {
		b.WriteString("个人任务状态暂不可用，请稍后重试。\n")
	}

	b.WriteString(fmt.Sprintf(
		"\n每日奖励：个人贡献 +%s，本周贡献 +%s，宗门声望 +%s。\n领取状态：%s\n\n",
		sectDailyTaskRewardContributionText,
		sectDailyTaskRewardContributionText,
		sectDailyTaskRewardPrestigeText,
		rewardStatus,
	))
	b.WriteString("完成全部个人任务后，可发送 `领取宗门任务奖励`。\n")
	b.WriteString("统计口径按北京时间计算。")

	b.WriteString("\n统计使用已保存数据，由后台更新；领取奖励时仍会校验数据有效性。")
	telegram.ReplyText(bot, chatID, b.String())
}

func countSectDailyTaskClaimsForDay(sectID int64, dayKey string) (int64, error) {
	if storage.DB == nil || sectID == 0 || strings.TrimSpace(dayKey) == "" {
		return 0, nil
	}
	var count int64
	if err := storage.DB.Model(&model.SectDailyTaskClaim{}).
		Where("sect_id = ? AND day_key = ?", sectID, dayKey).
		Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

func formatSectWeeklyTaskExcessText(actual float64, target float64) string {
	excess := sectWeeklyTaskExcessPercent(actual, target)
	if excess <= 0 {
		return ""
	}
	return fmt.Sprintf("超额 +%d%%", excess)
}

func handleClaimSectTaskReward(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID

	now := time.Now()
	dayKey := SectDayKey(now)

	listenHoursOverride := (*float64)(nil)
	if listenHoursFromABS, listenOK := getTodaySectListeningHoursFromABS(userID, now); listenOK {
		listenHoursOverride = &listenHoursFromABS
	} else if listenHoursFromCache, cacheOK := freshTodaySectListeningHoursFromCache(userID, now); cacheOK {
		listenHoursOverride = &listenHoursFromCache
	}

	var sectName string
	var completedTaskCount int
	var completedTaskNames []string
	var incompleteTaskSummaries []string
	var sectDailyTaskRewardContribution int
	var sectDailyTaskRewardPrestige int

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var member model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &member, false); err != nil {
			return err
		}

		var sect model.Sect
		if err := tx.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
			return err
		}
		sectName = sect.Name

		var rewardErr error
		sectDailyTaskRewardContribution, sectDailyTaskRewardPrestige, rewardErr = getSectDailyTaskRewardsTxChecked(tx, member.SectID)
		if rewardErr != nil {
			return rewardErr
		}

		tasks, tasksErr := getSectDailyTaskStatusesTx(tx, userID, member.SectID, now, listenHoursOverride)
		if tasksErr != nil {
			return tasksErr
		}
		completedTaskNames = getCompletedSectDailyTaskNames(tasks)
		incompleteTaskSummaries = getIncompleteSectDailyTaskSummaries(tasks)
		completedTaskCount = len(completedTaskNames)

		if completedTaskCount < len(tasks) {
			return storage.ErrSectDailyTaskNotAllCompleted
		}

		claim := model.SectDailyTaskClaim{
			SectID:             member.SectID,
			UserID:             userID,
			DayKey:             dayKey,
			CompletedTaskCount: completedTaskCount,
			RewardContribution: sectDailyTaskRewardContribution,
			RewardPrestige:     sectDailyTaskRewardPrestige,
		}

		if err := createSectDailyTaskClaimInTx(tx, &claim); err != nil {
			if storage.IsUniqueConstraintError(err) {
				return storage.ErrSectDailyTaskAlreadyClaimed
			}
			return err
		}

		sectRewardRes := tx.Model(&model.Sect{}).
			Where("id = ?", member.SectID).
			Updates(map[string]interface{}{
				"funds":    gorm.Expr("funds + ?", sectDailyTaskRewardContribution),
				"prestige": gorm.Expr("prestige + ?", sectDailyTaskRewardPrestige),
			})
		if sectRewardRes.Error != nil {
			return sectRewardRes.Error
		}
		if sectRewardRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_DAILY_TASK_SECT_REWARD_UPDATE_MISSED")
		}

		memberRewardRes := tx.Model(&model.SectMember{}).
			Where("id = ?", member.ID).
			Updates(map[string]interface{}{
				"contribution":        gorm.Expr("contribution + ?", sectDailyTaskRewardContribution),
				"weekly_contribution": gorm.Expr("weekly_contribution + ?", sectDailyTaskRewardContribution),
			})
		if memberRewardRes.Error != nil {
			return memberRewardRes.Error
		}
		if memberRewardRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_DAILY_TASK_MEMBER_REWARD_UPDATE_MISSED")
		}

		var updatedMember model.SectMember
		if err := tx.Select("id", "contribution").
			Where("id = ?", member.ID).
			First(&updatedMember).Error; err != nil {
			return err
		}

		return createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       member.SectID,
			UserID:       userID,
			Delta:        sectDailyTaskRewardContribution,
			Reason:       fmt.Sprintf("宗门每日任务奖励，完成 %d 项", completedTaskCount),
			RefType:      "sect_daily_task",
			RefID:        dayKey,
			BalanceAfter: updatedMember.Contribution,
		})
	})

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyTextToMessage(bot, msg, "道友尚未加入宗门，无法领取宗门任务奖励。")
		case "SECT_DAILY_TASK_NOT_ALL_COMPLETED":
			telegram.ReplyTextToMessage(bot, msg, sectDailyTaskIncompleteText(incompleteTaskSummaries))
		case "ALREADY_CLAIMED":
			telegram.ReplyTextToMessage(bot, msg, "今日宗门任务奖励已经领取过了。")
		default:
			log.Printf("宗门每日任务领奖失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyTextToMessage(bot, msg, "宗门任务奖励领取失败，请稍后再试。")
		}
		return
	}

	completedTaskText := strings.Join(completedTaskNames, ", ")
	if completedTaskText == "" {
		completedTaskText = "none"
	}

	telegram.ReplyTextToMessage(bot, msg, fmt.Sprintf(
		"宗门 **%s** 今日任务奖励已领取。\n"+
			"完成任务：`%d` 项（%s）\n"+
			"个人贡献：`+%d`\n"+
			"本周贡献：`+%d`\n"+
			"宗门声望：`+%d`",
		textfmt.EscapeMarkdown(sectName),
		completedTaskCount,
		textfmt.EscapeMarkdown(completedTaskText),
		sectDailyTaskRewardContribution,
		sectDailyTaskRewardContribution,
		sectDailyTaskRewardPrestige,
	))
}

func handleSettleSectWeeklyTaskReward(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID
	result, err := settleSectWeeklyTaskReward(time.Now(), userID, textfmt.GetTelegramDisplayName(msg.From), true)

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "道友尚未加入宗门，无法结算宗门周目标。")
		case "NO_PERMISSION":
			telegram.ReplyText(bot, chatID, "只有宗主或长老可以结算宗门周目标。")
		case "SECT_WEEKLY_TASK_NOT_ACHIEVED":
			telegram.ReplyText(bot, chatID, "本周宗门目标尚未达成，暂不可结算。")
		case "SECT_WEEKLY_TASK_ALREADY_SETTLED":
			telegram.ReplyText(bot, chatID, "本周宗门目标已经结算过了。")
		default:
			log.Printf("宗门周目标结算失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "宗门周目标结算失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"宗门 **%s** 周目标结算完成。\n"+
			"达成目标：`%d/3`\n"+
			"超额合计：`%d%%`\n"+
			"签到：`%d/%d`\n"+
			"听书：`%.1f/%d` 小时\n"+
			"个人任务：`%d/%d`\n\n"+
			"宗门资金奖励：`%d`\n"+
			"宗门声望奖励：`%d`",
		textfmt.EscapeMarkdown(result.SectName),
		result.Reward.AchievedCount,
		result.Reward.ExcessPercentTotal,
		result.Stats.SignCount,
		SectWeeklySignTarget,
		result.Stats.ListenHours,
		SectWeeklyListenHourTarget,
		result.Stats.TaskClaimCount,
		SectWeeklyTaskTarget,
		result.Reward.Funds,
		result.Reward.Prestige,
	))
}

func settleSectWeeklyTaskReward(now time.Time, actorID int64, actorName string, requireOperatorPermission bool) (SectWeeklyTaskSettlementResult, error) {
	var result SectWeeklyTaskSettlementResult
	err := storage.RetrySQLiteTransaction(storage.DB, func(tx *gorm.DB) error {
		var member model.SectMember
		if err := loadSectMemberByUserInTx(tx, actorID, &member, false); err != nil {
			return err
		}
		if requireOperatorPermission && !canUpgradeSectAsset(member.Role) {
			return storage.ErrSectNoPermission
		}
		targetTime, err := sectWeeklyTaskManualSettlementTargetTx(tx, member.SectID, now)
		if err != nil {
			return err
		}
		var txResult SectWeeklyTaskSettlementResult
		if err := SettleSectWeeklyTaskRewardForSectTx(tx, member.SectID, targetTime, actorID, actorName, &txResult); err != nil {
			return err
		}
		result = txResult
		return nil
	})
	if err != nil {
		return SectWeeklyTaskSettlementResult{}, err
	}
	return result, nil
}

func sectWeeklyTaskManualSettlementTargetTx(tx *gorm.DB, sectID int64, now time.Time) (time.Time, error) {
	currentWeekStart := SectWeekStart(now)
	manualPreviousWeekCutoff := currentWeekStart.Add(time.Duration(storage.SectWeeklyTaskAutoSettleHour) * time.Hour)
	if now.Before(manualPreviousWeekCutoff) {
		return now, nil
	}

	previousWeek := currentWeekStart.AddDate(0, 0, -7)
	var settlement model.SectWeeklyTaskSettlement
	if err := tx.Where("sect_id = ? AND week_key = ?", sectID, previousWeek.Format("2006-01-02")).First(&settlement).Error; err == nil {
		return now, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return time.Time{}, err
	}
	return previousWeek, nil
}

func SettleSectWeeklyTaskRewardForSectTx(tx *gorm.DB, sectID int64, now time.Time, actorID int64, actorName string, result *SectWeeklyTaskSettlementResult) error {
	var sect model.Sect
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ?", sectID).
		First(&sect).Error; err != nil {
		return err
	}

	stats, err := querySectWeeklyTaskStatsTx(tx, sectID, now)
	if err != nil {
		return err
	}
	reward := calculateSectWeeklyTaskReward(stats.SignCount, stats.ListenHours, stats.TaskClaimCount)
	if reward.AchievedCount <= 0 || reward.Funds <= 0 || reward.Prestige <= 0 {
		return storage.ErrSectWeeklyTaskNotAchieved
	}

	settlement := model.SectWeeklyTaskSettlement{
		SectID:             sectID,
		WeekKey:            stats.WeekKey,
		SignCount:          stats.SignCount,
		ListenHours:        stats.ListenHours,
		TaskClaimCount:     stats.TaskClaimCount,
		AchievedCount:      reward.AchievedCount,
		ExcessPercentTotal: reward.ExcessPercentTotal,
		RewardFunds:        reward.Funds,
		RewardPrestige:     reward.Prestige,
		SettledByID:        actorID,
		SettledByName:      actorName,
	}
	if err := createSectWeeklyTaskSettlementInTx(tx, &settlement); err != nil {
		return err
	}

	weeklyRewardRes := tx.Model(&model.Sect{}).
		Where("id = ?", sectID).
		Updates(map[string]interface{}{
			"funds":    gorm.Expr("funds + ?", reward.Funds),
			"prestige": gorm.Expr("prestige + ?", reward.Prestige),
		})
	if weeklyRewardRes.Error != nil {
		return weeklyRewardRes.Error
	}
	if weeklyRewardRes.RowsAffected == 0 {
		return fmt.Errorf("SECT_WEEKLY_TASK_REWARD_UPDATE_MISSED")
	}

	fundsAfter, err := readSectFundsInTx(tx, sectID)
	if err != nil {
		return err
	}
	prestigeAfter, err := readSectPrestigeInTx(tx, sectID)
	if err != nil {
		return err
	}

	if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
		SectID:       sectID,
		UserID:       actorID,
		Delta:        reward.Funds,
		Reason:       formatSectWeeklyTaskSettlementReason(stats, reward, "宗门资金"),
		RefType:      "sect_weekly_task_reward_funds",
		RefID:        stats.WeekKey,
		BalanceAfter: fundsAfter,
	}); err != nil {
		return err
	}

	if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
		SectID:       sectID,
		UserID:       actorID,
		Delta:        reward.Prestige,
		Reason:       formatSectWeeklyTaskSettlementReason(stats, reward, "宗门声望"),
		RefType:      "sect_weekly_task_reward_prestige",
		RefID:        stats.WeekKey,
		BalanceAfter: prestigeAfter,
	}); err != nil {
		return err
	}

	if result != nil {
		*result = SectWeeklyTaskSettlementResult{
			SectID:   sectID,
			SectName: sect.Name,
			Stats:    stats,
			Reward:   reward,
		}
	}
	return nil
}

func formatSectWeeklyTaskSettlementReason(stats sectWeeklyTaskStats, reward sectWeeklyTaskReward, assetName string) string {
	return fmt.Sprintf(
		"宗门周目标结算：%s；周期=%s；签到=%d/%d；听书=%.1f/%d 小时；任务=%d/%d；达成=%d/3；基础奖励=+%d/+%d；超额=%d%%；超额奖励=+%d/+%d；总奖励=+%d/+%d",
		assetName,
		stats.WeekKey,
		stats.SignCount,
		SectWeeklySignTarget,
		stats.ListenHours,
		SectWeeklyListenHourTarget,
		stats.TaskClaimCount,
		SectWeeklyTaskTarget,
		reward.AchievedCount,
		reward.BaseFunds,
		reward.BasePrestige,
		reward.ExcessPercentTotal,
		reward.ExcessFunds,
		reward.ExcessPrestige,
		reward.Funds,
		reward.Prestige,
	)
}

func sameDailyListeningInput(a, b model.DailyListeningStat) bool {
	return a.AbsUserID == b.AbsUserID && a.RawSeconds == b.RawSeconds && a.OfficialRawSeconds == b.OfficialRawSeconds && a.CappedSeconds == b.CappedSeconds && a.EffectiveHours == b.EffectiveHours && a.ValidationJSON == b.ValidationJSON && a.Source == b.Source && a.FetchStatus == b.FetchStatus && a.RefreshReason == b.RefreshReason
}
