package activity

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/announcements"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func drawLotteryActivity(bot *tgbotapi.BotAPI, activityID uint, reason string, actorID int64) error {
	var activity model.LotteryActivity
	var participantCount int
	var winnerCount int
	var drawWinners []lotteryDrawWinnerInfo
	totalEntryCost := 0
	fusionPoolPoints := 0
	fusionBurst := false

	err := storage.RunFusionPoolLockedTransaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.LotteryActivity{}).
			Where("id = ? AND status = ?", activityID, lotteryStatusActive).
			Update("status", lotteryStatusDrawing)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrLotteryNotActive
		}

		if err := tx.First(&activity, activityID).Error; err != nil {
			return err
		}
		// Never reroll an activity that already has settlement evidence.
		if activity.DrawnAt != nil || activity.ClaimDeadlineAt != nil || activity.WinnersCount != 0 || activity.TotalEntryCost != 0 || activity.TotalRefundPoints != 0 || activity.FusionPoolPoints != 0 {
			return fmt.Errorf("抽奖已有结算记录，请人工核查状态，不能重复开奖")
		}
		var existingWinners int64
		if err := tx.Unscoped().Model(&model.LotteryWinner{}).Where("activity_id = ?", activityID).Count(&existingWinners).Error; err != nil {
			return err
		}
		if existingWinners > 0 {
			return fmt.Errorf("抽奖已有中奖记录，请人工核查状态，不能重复开奖")
		}

		var participants []model.LotteryParticipant
		if err := tx.Where("activity_id = ? AND deleted_at IS NULL", activityID).
			Order("id asc").
			Find(&participants).Error; err != nil {
			return err
		}
		participantCount = len(participants)
		for _, participant := range participants {
			if participant.EntryCost > 0 {
				totalEntryCost += participant.EntryCost
			}
		}

		now := time.Now()
		claimDeadline := lotteryClaimDeadline(activity, now)
		activity.DrawnAt = &now
		activity.ClaimDeadlineAt = &claimDeadline
		activity.Status = lotteryStatusDrawn

		if len(participants) == 0 {
			activity.Status = lotteryStatusClosed
			closeRes := tx.Model(&model.LotteryActivity{}).
				Where("id = ?", activityID).
				Updates(map[string]interface{}{
					"status":            lotteryStatusClosed,
					"drawn_at":          &now,
					"claim_deadline_at": &claimDeadline,
					"result_note":       "无人参与，活动自动关闭",
				})
			if closeRes.Error != nil {
				return closeRes.Error
			}
			if closeRes.RowsAffected == 0 {
				return fmt.Errorf("LOTTERY_DRAW_CLOSE_UPDATE_MISSED")
			}
			if reason == "manual" && actorID != 0 {
				if err := storage.WriteAuditLogInTx(tx, actorID, "FORCE_DRAW_LOTTERY", fmt.Sprintf("%d", activityID), 0, "超级管理员手动触发抽奖开奖，活动无人参与并关闭"); err != nil {
					return err
				}
			}
			return queueLotteryResult(tx, activity, participantCount, winnerCount, drawWinners)
		}

		var prizes []model.LotteryPrize
		if err := tx.Where("activity_id = ? AND deleted_at IS NULL", activityID).
			Order("id asc").
			Find(&prizes).Error; err != nil {
			return err
		}

		prizeSlots := make([]model.LotteryPrize, 0)
		for _, prize := range prizes {
			for i := 0; i < prize.Quantity; i++ {
				prizeSlots = append(prizeSlots, prize)
			}
		}
		if len(prizeSlots) == 0 {
			return fmt.Errorf("NO_PRIZES")
		}

		if err := shuffleLotteryParticipants(participants); err != nil {
			return fmt.Errorf("shuffle lottery participants: %w", err)
		}
		if err := shuffleLotteryPrizes(prizeSlots); err != nil {
			return fmt.Errorf("shuffle lottery prizes: %w", err)
		}

		winnerCount = len(prizeSlots)
		if len(participants) < winnerCount {
			winnerCount = len(participants)
		}

		for i := 0; i < winnerCount; i++ {
			p := participants[i]
			prize := prizeSlots[i]
			winner := model.LotteryWinner{
				ActivityID: activityID,
				UserID:     p.UserID,
				UserName:   p.UserName,
				PrizeID:    prize.ID,
				PrizeType:  prize.PrizeType,
				Amount:     prize.Amount,
				Status:     lotteryWinnerPending,
			}
			created, err := createLotteryWinnerInTx(tx, &winner)
			if err != nil {
				return err
			}
			if !created {
				continue
			}
			drawWinners = append(drawWinners, lotteryDrawWinnerInfo{
				WinnerID:    winner.ID,
				UserID:      p.UserID,
				UserName:    p.UserName,
				PrizeType:   prize.PrizeType,
				Amount:      prize.Amount,
				DisplayName: prize.DisplayName,
			})
		}

		fusionPoolPoints = totalEntryCost / 10
		if fusionPoolPoints > 0 {
			var err error
			_, fusionBurst, err = storage.AddPointsToFusionPoolInTx(tx, fusionPoolPoints)
			if err != nil {
				return err
			}
		}
		activity.TotalEntryCost = totalEntryCost
		activity.TotalRefundPoints = 0
		activity.FusionPoolPoints = fusionPoolPoints

		drawRes := tx.Model(&model.LotteryActivity{}).
			Where("id = ?", activityID).
			Updates(map[string]interface{}{
				"status":              lotteryStatusDrawn,
				"drawn_at":            &now,
				"claim_deadline_at":   &claimDeadline,
				"winners_count":       winnerCount,
				"total_entry_cost":    totalEntryCost,
				"total_refund_points": 0,
				"fusion_pool_points":  fusionPoolPoints,
				"result_note":         fmt.Sprintf("reason=%s participants=%d winners=%d", textfmt.FormatPlainValue(reason), participantCount, winnerCount),
			})
		if drawRes.Error != nil {
			return drawRes.Error
		}
		if drawRes.RowsAffected == 0 {
			return fmt.Errorf("LOTTERY_DRAW_RESULT_UPDATE_MISSED")
		}
		if reason == "manual" && actorID != 0 {
			if err := storage.WriteAuditLogInTx(tx, actorID, "FORCE_DRAW_LOTTERY", fmt.Sprintf("%d", activityID), 0, fmt.Sprintf("超级管理员手动触发抽奖开奖，参与=%d 中奖=%d", participantCount, winnerCount)); err != nil {
				return err
			}
		}
		return queueLotteryResult(tx, activity, participantCount, winnerCount, drawWinners)
	})

	if err != nil {
		return err
	}

	notifyLotteryDrawn(bot, activity, participantCount, winnerCount, drawWinners)
	if fusionBurst {
		telegram.NotifyFusionPoolBurst(bot, config.AppConfig.NoticeGroupID, "积分抽奖福泽回流")
	}
	return nil
}

func lotteryClaimDuration(_ model.LotteryActivity) time.Duration {
	return lotteryClaimValidDuration
}

func lotteryClaimDeadline(activity model.LotteryActivity, now time.Time) time.Time {
	return now.Add(lotteryClaimDuration(activity))
}

func lotteryResultBody(db *gorm.DB, activity model.LotteryActivity, participantCount int, winnerCount int, winners []lotteryDrawWinnerInfo) announcements.MessageBody {
	names := storage.LoadGroupNames(db, winners, func(winner lotteryDrawWinnerInfo) int64 { return winner.UserID })
	return renderLotteryResult(activity, participantCount, winnerCount, winners, names, false)
}

func renderLotteryResult(activity model.LotteryActivity, participantCount int, winnerCount int, winners []lotteryDrawWinnerInfo, names storage.GroupNames, linked bool) announcements.MessageBody {
	escape := func(text string) string { return text }
	if linked {
		escape = html.EscapeString
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("🎲 积分抽奖《%s》已开奖\n\n", escape(textfmt.LotteryDisplayText(activity.Title, 80, "-"))))
	b.WriteString(fmt.Sprintf("参与人数：%d\n", participantCount))
	b.WriteString(fmt.Sprintf("中奖名额：%d\n", winnerCount))
	if activity.TotalEntryCost > 0 {
		b.WriteString(fmt.Sprintf("总参与积分：%d\n", activity.TotalEntryCost))
		b.WriteString(fmt.Sprintf("注入天道奖池：%d\n", activity.FusionPoolPoints))
	}
	if activity.ClaimDeadlineAt != nil {
		b.WriteString("领奖截止：" + formatLotteryClaimDeadline(activity) + "\n")
	}
	if len(winners) == 0 {
		b.WriteString("\n本期无人中奖。")
		return lotterySummaryBody(b.String(), nil, "", linked)
	}
	b.WriteString("\n中奖者：\n")
	lines := make([]string, 0, len(winners))
	for i, winner := range winners {
		name := names.Or(winner.UserID, textfmt.TelegramNameText(winner.UserName, 80))
		if linked {
			name = textfmt.TelegramNameHTML(winner.UserID, name)
		} else {
			name = textfmt.TelegramNameMention(winner.UserID, name, textfmt.TelegramNameMaxUTF16)
		}
		lines = append(lines, fmt.Sprintf("%d. %s - %s\n", i+1, name, escape(lotteryPrizeDisplayText(winner.PrizeType, winner.Amount, winner.DisplayName))))
	}
	footer := "\n领奖方式：点击「领取奖励」按钮进入 Bot，点击 Start / 开始后查看并领取本人奖项。\n开奖后 24 小时内领取，逾期未领取自动失效。"
	return lotterySummaryBody(b.String(), lines, footer, linked)
}

func renderRecordedLotteryResult(activity model.LotteryActivity, participantCount, winnerCount int, linked bool) (announcements.MessageBody, error) {
	var body announcements.MessageBody
	err := storage.RetrySQLiteBusy(lotteryReadAttempts, func() error {
		return storage.DB.Transaction(func(tx *gorm.DB) error {
			var winners []lotteryDrawWinnerInfo
			if err := tx.Model(&model.LotteryWinner{}).
				Select("lottery_winners.user_id, lottery_winners.user_name, lottery_winners.prize_type, lottery_winners.amount, lottery_prizes.display_name").
				Joins("LEFT JOIN lottery_prizes ON lottery_prizes.id = lottery_winners.prize_id").
				Where("lottery_winners.activity_id = ?", activity.ID).
				Order("lottery_winners.id ASC").Scan(&winners).Error; err != nil {
				return err
			}
			names, err := storage.LoadGroupNamesChecked(tx, winners, func(winner lotteryDrawWinnerInfo) int64 { return winner.UserID })
			if err != nil {
				return err
			}
			body = renderLotteryResult(activity, participantCount, winnerCount, winners, names, linked)
			return nil
		})
	})
	return body, err
}

func lotteryGroupResultJob(bot *tgbotapi.BotAPI, activity model.LotteryActivity, targetChatID int64, participantCount, winnerCount int) telegram.TelegramAsyncJob {
	return telegram.TelegramAsyncJob{
		Kind:        "lottery_result_announce",
		DedupeKey:   fmt.Sprintf("lottery_result:%d", activity.ID),
		Priority:    telegram.TelegramAsyncPriorityNormal,
		MaxAttempts: 1,
		Send: func() error {
			body, err := renderRecordedLotteryResult(activity, participantCount, winnerCount, true)
			if err != nil {
				return err
			}
			return sendLotteryResultAnnouncementSync(bot, activity.ID, targetChatID, body.Text)
		},
	}
}

func notifyLotteryDrawn(bot *tgbotapi.BotAPI, activity model.LotteryActivity, participantCount int, winnerCount int, winners []lotteryDrawWinnerInfo) {
	targetChatID := activity.AnnounceChatID
	if targetChatID == 0 {
		targetChatID = config.AppConfig.NoticeGroupID
	}
	if targetChatID != 0 && !activity.AnnounceIsChannel {
		job := lotteryGroupResultJob(bot, activity, targetChatID, participantCount, winnerCount)
		if !telegram.EnqueueTelegramAsync(job) {
			log.Printf("⚠️ 抽奖开奖结果公告异步入队失败，改为同步发送: activity=%d chat=%d", activity.ID, targetChatID)
			if err := job.Send(); err != nil {
				log.Printf("⚠️ 抽奖开奖结果公告同步发送失败: activity=%d chat=%d err=%s", activity.ID, targetChatID, textfmt.FormatTelegramSendError(err))
			}
		}
	}
	body := lotteryResultBody(storage.DB, activity, participantCount, winnerCount, winners)
	message := tgbotapi.NewMessage(0, body.Text)
	message.Entities = body.Entities
	telegram.NotifySuperAdminsMessage(bot, message)
	notifyLotteryWinnersPrivately(bot, activity, winners)
}

func sendLotteryResultAnnouncementSync(bot *tgbotapi.BotAPI, activityID uint, targetChatID int64, text string) error {
	message := telegram.NewHTMLMessage(targetChatID, text)
	message.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(lotteryLinkRow(bot, "领取奖励", "lottery_claim"))
	sentMsg, err := telegram.SendNoAutoDelete(bot, message)
	if err != nil {
		log.Printf("⚠️ 抽奖开奖群内公告发送失败: activity=%d chat=%d err=%s", activityID, targetChatID, textfmt.FormatTelegramSendError(err))
		return err
	}

	resultPinned := pinLotteryMessage(bot, targetChatID, sentMsg.MessageID, activityID, "result")
	res := storage.DB.Model(&model.LotteryActivity{}).
		Where("id = ?", activityID).
		Updates(map[string]interface{}{
			"announce_chat_id":  targetChatID,
			"result_message_id": sentMsg.MessageID,
			"result_pinned":     resultPinned,
		})
	if res.Error != nil {
		err := res.Error
		log.Printf("⚠️ 抽奖结果公告记录失败: activity=%d chat=%d message=%d err=%s", activityID, targetChatID, sentMsg.MessageID, textfmt.FormatPlainError(err))
	}
	if res.Error == nil && res.RowsAffected == 0 {
		log.Printf("lottery result announcement record update missed: activity=%d chat=%d message=%d", activityID, targetChatID, sentMsg.MessageID)
	}
	return nil
}

func notifyLotteryWinnersPrivately(bot *tgbotapi.BotAPI, activity model.LotteryActivity, winners []lotteryDrawWinnerInfo) {
	if len(winners) == 0 {
		return
	}

	for _, winner := range winners {
		var recipient model.LotteryWinner
		err := storage.RetrySQLiteBusy(lotteryReadAttempts, func() error {
			return storage.DB.Select("user_id", "user_name").
				Where("id = ? AND activity_id = ?", winner.WinnerID, activity.ID).Take(&recipient).Error
		})
		if err != nil {
			log.Printf("⚠️ 抽奖中奖私聊收件人读取失败: activity=%d winner=%d err=%s", activity.ID, winner.WinnerID, textfmt.FormatPlainError(err))
			notifyLotteryRecipientReadFailure(bot, activity.ID, winner.WinnerID)
			continue
		}
		text := fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：%s\n领奖截止：%s\n\n请点击「领取奖励」按钮私聊领取。\n开奖后 24 小时内领取，逾期未领取自动失效。", textfmt.LotteryDisplayText(activity.Title, 80, "-"), lotteryPrizeDisplayText(winner.PrizeType, winner.Amount, winner.DisplayName), formatLotteryClaimDeadline(activity))
		if _, err := sendLotteryButtonText(bot, recipient.UserID, text, "领取奖励", "lottery_claim"); err != nil {
			log.Printf("⚠️ 抽奖中奖私聊提醒失败: activity=%d user=%d err=%s", activity.ID, recipient.UserID, textfmt.FormatTelegramSendError(err))
			name := storage.GroupNameIn(storage.DB, recipient.UserID, recipient.UserName)
			telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 抽奖 #%d 的中奖提醒未能送达 %s，请人工通知。\nTG ID：%d", activity.ID, textfmt.TelegramNameMention(recipient.UserID, name, textfmt.TelegramNameMaxUTF16), recipient.UserID))
		}
	}
}

func notifyLotteryRecipientReadFailure(bot *tgbotapi.BotAPI, activityID, winnerID uint) {
	if bot == nil || config.AppConfig == nil {
		return
	}
	command := textfmt.Copyable(fmt.Sprintf("抽奖详情 %d", activityID))
	text := fmt.Sprintf("⚠️ 抽奖 #%d 的中奖记录 #%d 暂时无法读取收件人，中奖提醒待人工补发。\n请发送 %s，按中奖记录编号核对当前账号。", activityID, winnerID, command)
	for adminID := range config.AppConfig.AdminIDs {
		if !telegram.NotifySuperAdminPlain(bot, adminID, text) {
			if _, err := telegram.SendNoAutoDelete(bot, tgbotapi.NewMessage(adminID, text)); err != nil {
				log.Printf("⚠️ 抽奖收件人读取异常的管理员通知未能发送: activity=%d winner=%d admin=%d err=%s", activityID, winnerID, adminID, textfmt.FormatTelegramSendError(err))
			}
		}
	}
}

func lotteryPrizeText(prizeType string, amount int) string {
	switch prizeType {
	case lotteryPrizePoints:
		return fmt.Sprintf("%d 积分", amount)
	case lotteryPrizeInvite:
		return "邀请码"
	case lotteryPrizeWhitelist:
		return "永久白名单卡"
	case lotteryPrizeRenew:
		return fmt.Sprintf("%d 天续期卡", amount)
	case lotteryPrizePill:
		return "丹药"
	case lotteryPrizeManual:
		return "联系管理员领奖"
	case lotteryPrizeCustomCode:
		return "自定义卡密"
	default:
		return prizeType
	}
}

func lotteryPrizeDisplayText(prizeType string, amount int, displayName string) string {
	name := strings.TrimSpace(displayName)
	switch prizeType {
	case lotteryPrizePill:
		return fmt.Sprintf("丹药【%s】", textfmt.LotteryDisplayText(name, 80, "丹药"))
	case lotteryPrizeManual:
		return fmt.Sprintf("人工奖品【%s】", textfmt.LotteryDisplayText(name, 80, "特殊奖品"))
	case lotteryPrizeCustomCode:
		return fmt.Sprintf("自定义卡密【%s】", textfmt.LotteryDisplayText(name, 80, "卡密奖品"))
	default:
		return lotteryPrizeText(prizeType, amount)
	}
}

func lotteryPointDescriptionTitle(title string) string {
	return textfmt.LotteryDisplayText(title, 80, "-")
}

func claimLotteryWinner(activity model.LotteryActivity, winner model.LotteryWinner) (string, error) {
	var reply string
	expiredInTx := false

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("id = ? AND status = ?", activity.ID, lotteryStatusDrawn).First(&activity).Error; err != nil {
			return err
		}
		if activity.ClaimDeadlineAt == nil {
			return fmt.Errorf("LOTTERY_CLAIM_DEADLINE_MISSING")
		}
		var current model.LotteryWinner
		if err := tx.Where("id = ? AND activity_id = ? AND user_id = ?", winner.ID, activity.ID, winner.UserID).First(&current).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("WINNER_NOT_PENDING")
			}
			return err
		}

		if current.Status == lotteryWinnerClaimed {
			if current.RewardDeliveredAt != nil {
				return errLotteryAlreadyClaimed
			}
			var err error
			reply, err = decryptLotteryRewardResult(current)
			return err
		}
		if current.Status == lotteryWinnerExpired {
			return storage.ErrLotteryClaimExpired
		}
		if current.Status != lotteryWinnerPending {
			return fmt.Errorf("LOTTERY_WINNER_NOT_PENDING")
		}
		now := time.Now()
		if lotteryWinnerShouldExpire(activity, current, now) {
			expired, err := expireLotteryWinnerInTx(tx, activity.ID, current.ID, current.UserID, "claim deadline exceeded in claim tx")
			if err != nil {
				return err
			}
			expiredInTx = expired
			return nil
		}

		markRes := tx.Model(&model.LotteryWinner{}).
			Where("id = ? AND activity_id = ? AND user_id = ? AND status = ?", current.ID, activity.ID, current.UserID, lotteryWinnerPending).
			Updates(map[string]interface{}{
				"status":     lotteryWinnerClaimed,
				"claimed_at": &now,
			})
		if markRes.Error != nil {
			return markRes.Error
		}
		if markRes.RowsAffected == 0 {
			return fmt.Errorf("LOTTERY_WINNER_CLAIM_MARK_MISSED")
		}
		current.Status = lotteryWinnerClaimed
		current.ClaimedAt = &now

		switch current.PrizeType {
		case lotteryPrizePoints:
			if err := storage.ApplyPointDeltaInTx(
				tx,
				current.UserID,
				current.Amount,
				"lottery_reward",
				fmt.Sprintf("积分抽奖《%s》中奖奖励", lotteryPointDescriptionTitle(activity.Title)),
				"lottery",
				fmt.Sprintf("%d", activity.ID),
			); err != nil {
				return err
			}
			reply = fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：%d 积分\n\n灵石已自动入账。", textfmt.LotteryDisplayText(activity.Title, 80, "-"), current.Amount)

		case lotteryPrizeInvite:
			code, err := createLotteryInviteCodeInTx(tx)
			if err != nil {
				return err
			}
			current.PrizeCodePreview = security.MaskSecret(code)
			reply = fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：邀请码\n\n你的专属邀请码：%s", textfmt.LotteryDisplayText(activity.Title, 80, "-"), textfmt.Copyable(code))

		case lotteryPrizeRenew:
			code, err := createLotteryRenewCodeInTx(tx, current.Amount)
			if err != nil {
				return err
			}
			current.PrizeCodePreview = security.MaskSecret(code)
			reply = fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：%d 天续期卡\n\n你的专属续期卡：%s", textfmt.LotteryDisplayText(activity.Title, 80, "-"), current.Amount, textfmt.Copyable(code))

		case lotteryPrizeWhitelist:
			code, err := createLotteryWhitelistCodeInTx(tx, activity.CreatedByID)
			if err != nil {
				return err
			}
			current.PrizeCodePreview = security.MaskSecret(code)
			reply = fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：永久白名单卡\n\n你的专属白名单卡：%s\n\n请私聊发送 %s，按提示兑换。兑换需已有正式听书账号；已是白名单或超级管理员不能兑换，卡密不会消耗。", textfmt.LotteryDisplayText(activity.Title, 80, "-"), textfmt.Copyable(code), textfmt.Copyable("兑换白名单"))

		case lotteryPrizePill:
			itemName, err := getLotteryPrizeDisplayNameInTx(tx, activity.ID, current)
			if err != nil {
				return err
			}
			if !isLotteryPillPrizeName(itemName) {
				return fmt.Errorf("INVALID_PILL_PRIZE")
			}
			if err := grantLotteryInventoryItemInTx(tx, current.UserID, itemName, 1); err != nil {
				return err
			}
			reply = fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：丹药【%s】 x1\n\n丹药已放入乾坤袋。", textfmt.LotteryDisplayText(activity.Title, 80, "-"), textfmt.LotteryDisplayText(itemName, 80, "丹药"))

		case lotteryPrizeManual:
			prizeName, err := getLotteryPrizeDisplayNameInTx(tx, activity.ID, current)
			if err != nil {
				return err
			}
			reply = fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：%s\n\n该奖品由管理员人工派发，请联系管理员领奖。", textfmt.LotteryDisplayText(activity.Title, 80, "-"), textfmt.LotteryDisplayText(prizeName, 80, "特殊奖品"))

		case lotteryPrizeCustomCode:
			prize, err := getLotteryPrizeInTx(tx, activity.ID, current)
			if err != nil {
				return err
			}
			code, err := decryptLotteryCustomCode(prize.SecretEncrypted)
			if err != nil {
				return err
			}
			current.PrizeCodePreview = security.MaskSecret(code)
			reply = fmt.Sprintf("🎲 恭喜中奖！\n\n活动：%s\n奖品：%s\n\n你的专属卡密：%s\n\n请妥善保存，Bot 不会在群内公开卡密。", textfmt.LotteryDisplayText(activity.Title, 80, "-"), textfmt.LotteryDisplayText(prize.DisplayName, 80, "卡密奖品"), textfmt.Copyable(code))

		default:
			return fmt.Errorf("UNKNOWN_PRIZE_TYPE")
		}

		encrypted, err := encryptLotteryRewardResult(reply, current)
		if err != nil {
			return err
		}
		resultRes := tx.Model(&model.LotteryWinner{}).Where("id = ? AND activity_id = ? AND user_id = ? AND status = ?", current.ID, activity.ID, current.UserID, lotteryWinnerClaimed).Updates(map[string]interface{}{"reward_result_encrypted": encrypted, "prize_code_preview": current.PrizeCodePreview})
		if resultRes.Error != nil {
			return resultRes.Error
		}
		if resultRes.RowsAffected == 0 {
			return fmt.Errorf("LOTTERY_REWARD_RESULT_SAVE_MISSED")
		}

		return createLotteryClaimLogInTx(tx, &model.LotteryClaimLog{
			ActivityID: activity.ID,
			WinnerID:   current.ID,
			UserID:     current.UserID,
			Action:     "claimed",
			Detail:     fmt.Sprintf("prize_type=%s amount=%d", current.PrizeType, current.Amount),
		})
	})

	if err != nil {
		return "", err
	}
	if expiredInTx {
		return "", storage.ErrLotteryClaimExpired
	}
	return reply, nil
}
