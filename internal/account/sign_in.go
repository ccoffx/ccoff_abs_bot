package account

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func ApplyPillAudioTimeInTx(tx *gorm.DB, userID int64, addHours float64) error {
	if tx == nil || userID == 0 || addHours <= 0 {
		return fmt.Errorf("INVALID_PILL_AUDIO_TIME")
	}
	now := time.Now()
	// 注意：cultivations 表没有 updated_at 列（Cultivation 未嵌入 gorm.Model），
	// 之前的 DoUpdates 误写了 "updated_at"，会导致 SQLite 报 "no such column: updated_at"，
	// 进而让整个吞服事务回滚，用户看到“系统繁忙”。这里只更新真实存在的列。
	res := tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"pill_audio_time": gorm.Expr("pill_audio_time + ?", addHours),
		}),
	}).Create(&model.Cultivation{
		UserID:           userID,
		PillAudioTime:    addHours,
		MajorRealm:       0,
		MinorRealm:       1,
		TribulationFails: 0,
		ConsolidateUntil: now.Add(-24 * time.Hour),
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("PILL_AUDIO_TIME_GRANT_MISSED")
	}
	return nil
}

func CreateItemUsageLogInTx(tx *gorm.DB, logEntry *model.ItemUsageLog) error {
	if tx == nil || logEntry == nil {
		return fmt.Errorf("ITEM_USAGE_LOG_INVALID")
	}
	entry := *logEntry
	entry.ItemName = strings.TrimSpace(entry.ItemName)
	if entry.UserID == 0 || entry.ItemName == "" {
		return fmt.Errorf("ITEM_USAGE_LOG_INVALID")
	}
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("ITEM_USAGE_LOG_CREATE_MISSED")
	}
	*logEntry = entry
	return nil
}

func CreateItemUsageQuotaIfMissingInTx(tx *gorm.DB, quota *model.ItemUsageQuota) error {
	if tx == nil || quota == nil {
		return fmt.Errorf("ITEM_USAGE_QUOTA_INVALID")
	}
	entry := *quota
	entry.ItemName = strings.TrimSpace(entry.ItemName)
	entry.PeriodKey = textfmt.FormatPlainValue(entry.PeriodKey)
	if entry.UserID == 0 || entry.ItemName == "" || entry.PeriodKey == "" {
		return fmt.Errorf("ITEM_USAGE_QUOTA_INVALID")
	}
	res := tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "user_id"},
			{Name: "item_name"},
			{Name: "period_key"},
		},
		TargetWhere: clause.Where{Exprs: []clause.Expression{
			clause.Eq{Column: clause.Column{Name: "deleted_at"}, Value: nil},
		}},
		DoNothing: true,
	}).Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	*quota = entry
	return nil
}

// Keep the next-reward hint and the actual draw on the same schedule.
var signMilestones = [...]struct{ day, low, high int }{
	{3, 1, 1}, {7, 2, 2}, {14, 3, 5}, {21, 5, 7}, {30, 8, 15},
}

func calculateCycleSignReward(dayInCycle int) (int, string, error) {
	for _, m := range signMilestones {
		if dayInCycle != m.day {
			continue
		}
		points := m.low
		var err error
		if m.low != m.high {
			points, err = security.RandomIntRange(m.low, m.high)
		}
		return points, fmt.Sprintf("连续签到%d天奖励", m.day), err
	}
	return 0, "", nil
}

func nextSignReward(day int) string {
	if day == 30 {
		day = 0
	}
	for _, m := range signMilestones {
		if m.day <= day {
			continue
		}
		reward := fmt.Sprint(m.low)
		if m.high != m.low {
			reward += fmt.Sprintf("～%d", m.high)
		}
		return fmt.Sprintf("🎁 再签到 %d 天，连签额外奖励 %s 积分", m.day-day, reward)
	}
	return ""
}

func signInDayInCycle(streakDays int) int {
	if streakDays <= 0 {
		return 1
	}
	return ((streakDays - 1) % 30) + 1
}

func createSignInLogInTx(tx *gorm.DB, logEntry *model.SignInLog) error {
	if tx == nil || logEntry == nil {
		return fmt.Errorf("SIGN_IN_LOG_INVALID")
	}
	res := tx.Create(logEntry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SIGN_IN_LOG_CREATE_MISSED")
	}
	return nil
}

func createSignInRewardClaimInTx(tx *gorm.DB, claim *model.SignInRewardClaim) error {
	if tx == nil || claim == nil {
		return fmt.Errorf("SIGN_IN_REWARD_CLAIM_INVALID")
	}
	entry := *claim
	entry.Description = textfmt.FormatPlainValue(entry.Description)
	entry.RefID = textfmt.FormatPlainValue(entry.RefID)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SIGN_IN_REWARD_CLAIM_CREATE_MISSED")
	}
	return nil
}

func createSignInStreakInTx(tx *gorm.DB, streak *model.SignInStreak) error {
	if tx == nil || streak == nil {
		return fmt.Errorf("SIGN_IN_STREAK_INVALID")
	}
	entry := *streak
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrConcurrentSignInRetry
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SIGN_IN_STREAK_CREATE_MISSED")
	}
	*streak = entry
	return nil
}

type signInResult struct {
	UserName string

	BaseBonus        int
	StreakBonus      int
	StreakRewardDesc string

	CurrentStreakDays int
	CycleSeq          int
	DayInCycle        int

	BalanceBeforeBase   int
	BalanceAfterBase    int
	BalanceAfterAll     int
	StreakRewardRefID   string
	StreakRewardGranted bool

	WasBroken bool
}

// handleUserSignIn 执行新版签到逻辑：
// 1. 不按月份统计；
// 2. 只按连续签到天数计算；
// 3. 30 天一轮，3/7/14/21/30 天发奖励；
// 4. 断签后下一次签到从 1 重新计算；
// 5. 使用 sign_in_logs 防重复签到，sign_in_reward_claims 防重复奖励。
func HandleUserSignIn(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	if msg == nil || msg.From == nil {
		return
	}

	userID := msg.From.ID
	chatID := msg.Chat.ID

	now := time.Now()
	todayKey := storage.SignInDateKey(now)
	yesterdayKey := storage.SignInDateKey(now.AddDate(0, 0, -1))

	var result signInResult

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		user, displayName, walletErr := storage.EnsureUserWalletInTx(tx, msg.From)
		if walletErr != nil {
			return walletErr
		}

		user.DisplayName = displayName
		result.UserName = user.GroupDisplayLabel()

		// 先用签到日志唯一索引兜底防止并发重复签到。
		// 这里先不 Create，等计算出 streak 后再写完整日志。
		var existingLog model.SignInLog
		if err := tx.Where("user_id = ? AND sign_date = ?", userID, todayKey).First(&existingLog).Error; err == nil {
			return storage.ErrAlreadySigned
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		baseBonus, randomErr := security.RandomIntRange(5, 10)
		if randomErr != nil {
			return randomErr
		}

		var streak model.SignInStreak
		err := tx.Where("user_id = ?", userID).First(&streak).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				streak = model.SignInStreak{
					UserID:            userID,
					CurrentStreakDays: 0,
					LongestStreakDays: 0,
					TotalSignDays:     0,
					LastSignDate:      "",
					CycleSeq:          1,
					BreakCount:        0,
				}
				if err := createSignInStreakInTx(tx, &streak); err != nil {
					return err
				}
			} else {
				return err
			}
		}

		oldStoredCycleSeq := streak.CycleSeq
		normalizedOldCycleSeq := oldStoredCycleSeq
		if normalizedOldCycleSeq <= 0 {
			normalizedOldCycleSeq = 1
		}
		oldLastSignDate := streak.LastSignDate
		oldCurrentStreakDays := streak.CurrentStreakDays
		oldTotalSignDays := streak.TotalSignDays
		oldBreakCount := streak.BreakCount

		newStreakDays := 1
		newCycleSeq := normalizedOldCycleSeq
		newBreakCount := oldBreakCount
		wasBroken := false

		switch {
		case streak.LastSignDate == "":
			newStreakDays = 1

		case streak.LastSignDate == todayKey:
			return storage.ErrAlreadySigned

		case streak.LastSignDate == yesterdayKey:
			newStreakDays = streak.CurrentStreakDays + 1
			if newStreakDays <= 0 {
				newStreakDays = 1
			}

			// 连续签到跨过 30 天周期边界时，进入下一轮。
			// 例如第 31 天为新一轮第 1 天，第 33 天触发新一轮 3 天奖励。
			if newStreakDays > 1 && (newStreakDays-1)%30 == 0 {
				newCycleSeq++
			}

		case streak.LastSignDate < yesterdayKey:
			newStreakDays = 1
			newCycleSeq++
			wasBroken = true
			newBreakCount++

		default:
			// last_sign_date 大于 today，说明系统时间或数据异常，禁止继续发奖。
			return storage.ErrSignDateInFuture
		}

		if newCycleSeq <= 0 {
			newCycleSeq = 1
		}

		dayInCycle := signInDayInCycle(newStreakDays)

		streak.CurrentStreakDays = newStreakDays
		if newStreakDays > streak.LongestStreakDays {
			streak.LongestStreakDays = newStreakDays
		}
		streak.TotalSignDays = oldTotalSignDays + 1
		streak.LastSignDate = todayKey
		streak.LastSignAt = &now
		streak.CycleSeq = newCycleSeq
		streak.BreakCount = newBreakCount

		streakRes := tx.Model(&model.SignInStreak{}).
			Where("id = ? AND user_id = ? AND last_sign_date = ? AND current_streak_days = ? AND total_sign_days = ? AND cycle_seq = ? AND break_count = ?",
				streak.ID, userID, oldLastSignDate, oldCurrentStreakDays, oldTotalSignDays, oldStoredCycleSeq, oldBreakCount).
			Updates(map[string]interface{}{
				"current_streak_days": streak.CurrentStreakDays,
				"longest_streak_days": streak.LongestStreakDays,
				"total_sign_days":     streak.TotalSignDays,
				"last_sign_date":      streak.LastSignDate,
				"last_sign_at":        streak.LastSignAt,
				"cycle_seq":           streak.CycleSeq,
				"break_count":         streak.BreakCount,
			})
		if streakRes.Error != nil {
			return streakRes.Error
		}
		if streakRes.RowsAffected == 0 {
			return storage.ErrConcurrentSignInRetry
		}

		// 写签到日志。唯一索引 user_id + sign_date 是最终防线。
		if err := createSignInLogInTx(tx, &model.SignInLog{
			UserID:          userID,
			SignDate:        todayKey,
			SignAt:          now,
			BasePoints:      baseBonus,
			StreakDaysAfter: newStreakDays,
			CycleSeq:        newCycleSeq,
			DayInCycle:      dayInCycle,
		}); err != nil {
			if storage.IsUniqueConstraintError(err) {
				return storage.ErrAlreadySigned
			}
			return err
		}

		streakBonus, streakDesc, rewardErr := calculateCycleSignReward(dayInCycle)
		if rewardErr != nil {
			return rewardErr
		}

		rewardGranted := false
		rewardRefID := ""

		if streakBonus > 0 {
			rewardRefID = fmt.Sprintf("sign_cycle:%d:%d:%d", userID, newCycleSeq, dayInCycle)

			claim := model.SignInRewardClaim{
				UserID:        userID,
				RewardType:    "cycle_streak",
				CycleSeq:      newCycleSeq,
				MilestoneDays: dayInCycle,
				Points:        streakBonus,
				Description:   streakDesc,
				RefID:         rewardRefID,
				ClaimedAt:     now,
			}

			if err := createSignInRewardClaimInTx(tx, &claim); err != nil {
				if storage.IsUniqueConstraintError(err) {
					// 理论上今天只能签到一次，不应走到这里。
					// 若并发或历史脏数据触发，则跳过奖励，避免重复发放。
					streakBonus = 0
					streakDesc = ""
				} else {
					return err
				}
			} else {
				rewardGranted = true
			}
		}

		if err := storage.ApplyPointDeltaInTx(
			tx,
			userID,
			baseBonus,
			"sign_in",
			fmt.Sprintf("每日签到获得 %d 积分", baseBonus),
			"sign_in",
			todayKey,
		); err != nil {
			return err
		}

		var afterBaseUser model.User
		if err := tx.Select("telegram_id", "username", "points").
			Where("telegram_id = ?", userID).
			First(&afterBaseUser).Error; err != nil {
			return err
		}

		result.BalanceBeforeBase = afterBaseUser.Points - baseBonus
		result.BalanceAfterBase = afterBaseUser.Points
		result.BalanceAfterAll = afterBaseUser.Points

		if streakBonus > 0 && rewardGranted {
			if err := storage.ApplyPointDeltaInTx(
				tx,
				userID,
				streakBonus,
				"sign_streak_bonus",
				fmt.Sprintf("%s，额外获得 %d 积分", streakDesc, streakBonus),
				"sign_cycle",
				rewardRefID,
			); err != nil {
				return err
			}

			var afterAllUser model.User
			if err := tx.Select("telegram_id", "username", "points").
				Where("telegram_id = ?", userID).
				First(&afterAllUser).Error; err != nil {
				return err
			}

			result.BalanceAfterAll = afterAllUser.Points
		}

		userSignRes := tx.Model(&model.User{}).
			Where("telegram_id = ?", userID).
			Update("last_sign_at", &now)
		if userSignRes.Error != nil {
			return userSignRes.Error
		}
		if userSignRes.RowsAffected == 0 {
			return fmt.Errorf("SIGN_USER_LAST_SIGN_UPDATE_MISSED")
		}
		if err := game.AwardSectContributionInTx(tx, userID, 1, "每日签到", "sign_in", todayKey); err != nil {
			return err
		}

		result.BaseBonus = baseBonus
		result.StreakBonus = streakBonus
		result.StreakRewardDesc = streakDesc
		result.CurrentStreakDays = newStreakDays
		result.CycleSeq = newCycleSeq
		result.DayInCycle = dayInCycle
		result.StreakRewardRefID = rewardRefID
		result.StreakRewardGranted = rewardGranted
		result.WasBroken = wasBroken

		return nil
	})

	if err != nil {
		switch storage.SignInErrorCode(err) {
		case "ALREADY_SIGNED":
			telegram.ReplyText(bot, chatID, "⚠️ 您今天已经打过卡啦，明天再来吧！")
		case "SIGN_DATE_IN_FUTURE":
			log.Printf("⚠️ 签到状态异常，last_sign_date 超前: user=%d today=%s", userID, textfmt.FormatPlainValue(todayKey))
			telegram.ReplyText(bot, chatID, "❌ 签到状态异常，请联系管理员处理。")
		case "CONCURRENT_SIGN_IN_RETRY":
			telegram.ReplyText(bot, chatID, "⚠️ 签到请求过于频繁，请稍后再试。")
		default:
			log.Printf("❌ 签到失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 签到失败，请稍后重试。")
		}
		return
	}

	// Rewards are already committed; refresh only an expired listening snapshot.
	listeningFreshness := game.CachedListeningFreshness(userID)

	cul := game.GetOrCreateCultivation(userID)
	realmStr := game.GetRealmName(cul)
	if cul == nil {
		telegram.ReplyText(bot, chatID, "⚠️ 签到成功，但斗气档案暂时读取失败，请稍后查看我的信息。")
		return
	}
	safeName := result.UserName
	if safeName == "" {
		safeName = "神秘道友"
	}

	sect := game.UserSectLabel(userID)
	bonus := 0
	breakdown := ""
	if result.StreakRewardGranted && result.StreakBonus > 0 {
		bonus = result.StreakBonus
		breakdown = fmt.Sprintf("\n　└ 签到 +%d · 连签 +%d", result.BaseBonus, bonus)
	}
	progress := result.DayInCycle * 10 / 30
	bar := strings.Repeat("▰", progress) + strings.Repeat("▱", 10-progress)
	reply := fmt.Sprintf("🎉 <b>签到成功</b>\n%s%s\n%s · 总修为 %.1f 小时\n\n"+
		"💰 本次获得 <b>+%s 积分</b>%s\n当前余额 <b>%s</b> 积分\n\n"+
		"🔥 连续签到 <b>%d</b> 天 · 第 %d 轮\n%s %d/30\n%s",
		textfmt.TelegramNameHTML(userID, textfmt.BoardName(safeName, sect)), html.EscapeString(sect), html.EscapeString(realmStr),
		cul.TotalAudioTime+cul.PillAudioTime, textfmt.Number(result.BaseBonus+bonus), breakdown, textfmt.Number(result.BalanceAfterAll),
		result.CurrentStreakDays, result.CycleSeq, bar, result.DayInCycle, nextSignReward(result.DayInCycle))
	if result.WasBroken {
		reply += "\n⚠️ 昨日未签到，本轮连签已重新开始。"
	}

	if listeningFreshness.Notice != "" {
		reply += "\n\n" + listeningFreshness.Notice
	}
	telegram.ReplyHTML(bot, chatID, reply)
}
