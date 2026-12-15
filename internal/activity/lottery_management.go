package activity

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/announcements"
	"ccoff-abs-bot/internal/background"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleLotteryDetailCommand(bot *tgbotapi.BotAPI, chatID int64, text string) {
	id, ok := parseTrailingUint(text)
	if !ok {
		telegram.SendPlainText(bot, chatID, "请按格式发送："+textfmt.Copyable("抽奖详情 活动ID"))
		return
	}

	var activity model.LotteryActivity
	if err := storage.DB.First(&activity, uint(id)).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.SendPlainText(bot, chatID, "抽奖活动不存在。")
		} else {
			log.Printf("lottery detail activity read failed: activity=%d err=%s", id, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, chatID, "抽奖详情读取失败，请稍后再试。")
		}
		return
	}

	var prizes []model.LotteryPrize
	if err := storage.DB.Where("activity_id = ? AND deleted_at IS NULL", activity.ID).Find(&prizes).Error; err != nil {
		log.Printf("⚠️ 抽奖详情读取奖品失败: activity=%d err=%s", activity.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "抽奖详情暂时读取失败：奖品记录不可用，请稍后重试。")
		return
	}

	var winners []model.LotteryWinner
	if err := storage.DB.Where("activity_id = ? AND deleted_at IS NULL", activity.ID).Order("id asc").Find(&winners).Error; err != nil {
		log.Printf("⚠️ 抽奖详情读取中奖记录失败: activity=%d err=%s", activity.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "抽奖详情暂时读取失败：中奖记录不可用，请稍后重试。")
		return
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("抽奖 #%d：%s\n", activity.ID, textfmt.LotteryDisplayText(activity.Title, 80, "-")))
	b.WriteString("状态：" + lotteryStatusText(activity.Status) + "\n")
	if participantCount, err := countLotteryParticipants(activity.ID); err != nil {
		b.WriteString("参与人数：读取失败\n")
	} else {
		b.WriteString(fmt.Sprintf("参与人数：%d\n", participantCount))
	}
	if activity.Mode == lotteryModeCount {
		b.WriteString(fmt.Sprintf("开奖规则：满 %d 人\n", activity.ParticipantLimit))
	} else if activity.DrawAt != nil {
		b.WriteString("开奖时间：" + activity.DrawAt.Format("2006-01-02 15:04") + "\n")
	}
	b.WriteString("领奖规则：开奖后 24 小时内点击「领取奖励」按钮私聊领取；逾期未领取自动失效。\n")
	if activity.ClaimDeadlineAt != nil {
		b.WriteString("领奖截止：" + formatLotteryClaimDeadline(activity) + "\n")
	}
	b.WriteString("\n奖品：\n")
	for _, p := range prizes {
		b.WriteString(fmt.Sprintf("- %s x %d\n", textfmt.LotteryDisplayText(p.DisplayName, 80, "-"), p.Quantity))
	}
	if len(winners) > 0 {
		b.WriteString("\n中奖记录：\n")
		names := storage.LoadGroupNames(storage.DB, winners, func(winner model.LotteryWinner) int64 { return winner.UserID })
		for _, w := range winners {
			delivery := ""
			if w.Status == lotteryWinnerClaimed {
				if w.RewardDeliveredAt == nil {
					delivery = " 领取结果待重发"
				} else {
					delivery = " 领取结果已送达"
				}
			}
			b.WriteString(fmt.Sprintf("- #%d %s（TG ID：%d） %s %d 状态:%s%s\n", w.ID, textfmt.TelegramNameMention(w.UserID, names.Or(w.UserID, w.UserName), 80), w.UserID, lotteryPrizeText(w.PrizeType, w.Amount), w.Amount, lotteryStatusText(w.Status), delivery))
		}
	}
	telegram.SendLongPlainText(bot, chatID, b.String())
}

func handleForceDrawLotteryCommand(bot *tgbotapi.BotAPI, chatID int64, actorID int64, text string) {
	id, ok := parseTrailingUint(text)
	if !ok {
		handleForceDrawLotteryCommandSync(bot, chatID, actorID, text)
		return
	}
	result := background.Submit(fmt.Sprintf("lottery_operation:%d", id), func() {
		if storage.GetUserRole(actorID) != "super_admin" {
			telegram.SendPlainText(bot, chatID, "❌ 抽奖管理权限已变化，任务已取消。")
			return
		}
		handleForceDrawLotteryCommandSync(bot, chatID, actorID, text)
	})
	if result == background.Full {
		telegram.SendPlainText(bot, chatID, "⏳ 后台任务较多，请稍后重试。")
	} else if result == background.Pending {
		telegram.SendPlainText(bot, chatID, "⏳ 本活动已有操作正在处理中，请在完成后再提交其他操作。")
	} else {
		telegram.SendPlainText(bot, chatID, "⏳ 抽奖操作已提交，完成后会通知您，可继续使用其他指令。")
	}
}

func handleForceDrawLotteryCommandSync(bot *tgbotapi.BotAPI, chatID int64, actorID int64, text string) {
	id, ok := parseTrailingUint(text)
	if !ok {
		telegram.SendPlainText(bot, chatID, "请按格式发送："+textfmt.Copyable("强制开奖 活动ID"))
		return
	}
	if err := drawLotteryActivity(bot, uint(id), "manual", actorID); err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 强制开奖失败："+textfmt.FormatPlainError(err))
		return
	}
	telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 抽奖 #%d 已强制开奖。", id))
}

func handleCancelLotteryCommand(bot *tgbotapi.BotAPI, chatID int64, actorID int64, text string) {
	id, ok := parseTrailingUint(text)
	if !ok {
		handleCancelLotteryCommandSync(bot, chatID, actorID, text)
		return
	}
	result := background.Submit(fmt.Sprintf("lottery_operation:%d", id), func() {
		if storage.GetUserRole(actorID) != "super_admin" {
			telegram.SendPlainText(bot, chatID, "❌ 抽奖管理权限已变化，任务已取消。")
			return
		}
		handleCancelLotteryCommandSync(bot, chatID, actorID, text)
	})
	if result == background.Full {
		telegram.SendPlainText(bot, chatID, "⏳ 后台任务较多，请稍后重试。")
	} else if result == background.Pending {
		telegram.SendPlainText(bot, chatID, "⏳ 本活动已有操作正在处理中，请在完成后再提交其他操作。")
	} else {
		telegram.SendPlainText(bot, chatID, "⏳ 抽奖操作已提交，完成后会通知您，可继续使用其他指令。")
	}
}

func handleCancelLotteryCommandSync(bot *tgbotapi.BotAPI, chatID int64, actorID int64, text string) {
	id, ok := parseTrailingUint(text)
	if !ok {
		telegram.SendPlainText(bot, chatID, "请按格式发送："+textfmt.Copyable("取消抽奖 活动ID"))
		return
	}

	refundTotal, err := cancelLotteryActivityWithFullRefund(uint(id), actorID)
	if err != nil {
		if errors.Is(err, storage.ErrLotteryNotActive) {
			telegram.SendPlainText(bot, chatID, "该抽奖不存在或已不能取消。")
			return
		}
		log.Printf("⚠️ 取消抽奖失败: activity=%d actor=%d err=%s", id, actorID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "❌ 取消抽奖失败，请稍后再试。")
		return
	}
	if refundTotal < 0 {
		telegram.SendPlainText(bot, chatID, "该抽奖不存在或已不能取消。")
		return
	}
	telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 抽奖 #%d 已取消，已全额退还参与积分 %d。", id, refundTotal))
}

func cancelLotteryActivityWithFullRefund(activityID uint, actorID int64) (int, error) {
	txRefundTotal := 0
	now := time.Now()

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		txRefundTotal = 0
		res := tx.Model(&model.LotteryActivity{}).
			Where("id = ? AND status = ?", activityID, lotteryStatusActive).
			Updates(map[string]interface{}{
				"status":            lotteryStatusClosed,
				"claim_deadline_at": &now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrLotteryNotActive
		}

		var activity model.LotteryActivity
		if err := tx.First(&activity, activityID).Error; err != nil {
			return err
		}

		var participants []model.LotteryParticipant
		if err := tx.Where("activity_id = ? AND deleted_at IS NULL", activityID).Find(&participants).Error; err != nil {
			return err
		}

		for _, participant := range participants {
			if participant.EntryCost <= 0 || participant.IsRefunded {
				continue
			}

			refundRes := tx.Model(&model.LotteryParticipant{}).
				Where("id = ? AND activity_id = ? AND is_refunded = ?", participant.ID, activity.ID, false).
				Updates(map[string]interface{}{
					"refund_points": participant.EntryCost,
					"is_refunded":   true,
					"refunded_at":   &now,
				})
			if refundRes.Error != nil {
				return refundRes.Error
			}
			if refundRes.RowsAffected == 0 {
				return fmt.Errorf("LOTTERY_CANCEL_REFUND_MARK_MISSED")
			}

			if err := storage.ApplyPointDeltaInTx(
				tx,
				participant.UserID,
				participant.EntryCost,
				"lottery_cancel_refund",
				fmt.Sprintf("积分抽奖《%s》取消，全额退还 %d 积分", lotteryPointDescriptionTitle(activity.Title), participant.EntryCost),
				"lottery",
				fmt.Sprintf("%d", activity.ID),
			); err != nil {
				return err
			}

			txRefundTotal += participant.EntryCost
		}

		totalRes := tx.Model(&model.LotteryActivity{}).
			Where("id = ?", activityID).
			Updates(map[string]interface{}{
				"total_refund_points": txRefundTotal,
			})
		if totalRes.Error != nil {
			return totalRes.Error
		}
		if totalRes.RowsAffected == 0 {
			return fmt.Errorf("LOTTERY_CANCEL_TOTAL_REFUND_UPDATE_MISSED")
		}
		if err := storage.WriteAuditLogInTx(tx, actorID, "CANCEL_LOTTERY", fmt.Sprintf("%d", activityID), 0, fmt.Sprintf("超级管理员取消积分抽奖活动，退还参与积分 %d", txRefundTotal)); err != nil {
			return err
		}
		if activity.AnnounceIsChannel {
			return announcements.Queue(tx, model.AnnouncementDelivery{Key: fmt.Sprintf("lottery:%d:cancel", activity.ID), Kind: "lottery_cancel", TargetChatID: activity.AnnounceChatID, ActorID: actorID, Text: fmt.Sprintf("🎲 抽奖《%s》已取消\n已全额退还参与积分，无需手动申请。", textfmt.LotteryDisplayText(activity.Title, 80, "-"))})
		}
		return nil
	})

	if err != nil {
		return -1, err
	}
	return txRefundTotal, nil
}

func parseTrailingUint(text string) (uint64, bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return 0, false
	}
	id, err := strconv.ParseUint(fields[len(fields)-1], 10, 64)
	return id, err == nil && id > 0
}

func countLotteryParticipants(activityID uint) (int64, error) {
	var count int64
	if err := storage.DB.Model(&model.LotteryParticipant{}).
		Where("activity_id = ? AND deleted_at IS NULL", activityID).
		Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

func lotteryStatusText(status string) string {
	switch status {
	case lotteryStatusActive:
		return "进行中"
	case lotteryStatusDrawing:
		return "开奖中"
	case lotteryStatusDrawn:
		return "已开奖"
	case lotteryStatusClosed:
		return "已关闭"
	default:
		return "未知状态"
	}
}

func shuffleLotteryParticipants(items []model.LotteryParticipant) error {
	for i := len(items) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		j := int(n.Int64())
		items[i], items[j] = items[j], items[i]
	}
	return nil
}

func shuffleLotteryPrizes(items []model.LotteryPrize) error {
	for i := len(items) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		j := int(n.Int64())
		items[i], items[j] = items[j], items[i]
	}
	return nil
}

func StartLotteryScheduler(bot *tgbotapi.BotAPI) {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()

		for range ticker.C {
			runLotterySchedulerTick(bot)
		}
	}()
	log.Println("✅ 积分抽奖定时开奖调度器已启动。")
}

func runLotterySchedulerTick(bot *tgbotapi.BotAPI) {
	now := time.Now()
	var lastID uint
	for {
		var dueActivities []model.LotteryActivity
		if err := storage.DB.Where(`status = ? AND id > ? AND (
			(mode = ? AND draw_at IS NOT NULL AND draw_at <= ?) OR
			(mode = ? AND participant_limit > 0 AND participant_limit <=
			 (SELECT COUNT(*) FROM lottery_participants WHERE activity_id = lottery_activities.id AND deleted_at IS NULL)))`,
			lotteryStatusActive, lastID, lotteryModeTime, now, lotteryModeCount).
			Order("id asc").
			Limit(20).
			Find(&dueActivities).Error; err != nil {
			log.Printf("⚠️ 查询到期抽奖失败: %s", textfmt.FormatPlainError(err))
			return
		}
		if len(dueActivities) == 0 {
			break
		}
		lastID = dueActivities[len(dueActivities)-1].ID
		for _, activity := range dueActivities {
			if err := drawLotteryActivity(bot, activity.ID, "scheduled", 0); err != nil && !errors.Is(err, storage.ErrLotteryNotActive) {
				log.Printf("⚠️ 定时抽奖开奖失败: activity=%d err=%s", activity.ID, textfmt.FormatPlainError(err))
				telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 定时抽奖 #%d 开奖失败：%s", activity.ID, textfmt.FormatPlainError(err)))
			}
		}
	}

	expirePendingLotteryRewards(now)
	unpinExpiredLotteryMessages(bot, now)
}

func unpinExpiredLotteryMessages(bot *tgbotapi.BotAPI, now time.Time) {
	var lastID uint
	for {
		var activities []model.LotteryActivity
		if err := storage.DB.Where("status IN ? AND claim_deadline_at IS NOT NULL AND claim_deadline_at <= ? AND pins_unpinned = ? AND id > ?", []string{lotteryStatusDrawn, lotteryStatusClosed}, now, false, lastID).
			Order("id asc").
			Limit(20).
			Find(&activities).Error; err != nil {
			log.Printf("⚠️ 查询待取消置顶抽奖失败: %s", textfmt.FormatPlainError(err))
			return
		}
		if len(activities) == 0 {
			return
		}
		lastID = activities[len(activities)-1].ID

		for _, activity := range activities {
			chatID := activity.AnnounceChatID
			if chatID == 0 {
				chatID = config.AppConfig.NoticeGroupID
			}
			unpinComplete := true
			if chatID != 0 {
				if activity.IntroMessageID > 0 && activity.IntroPinned {
					unpinComplete = unpinLotteryMessage(bot, chatID, activity.IntroMessageID, activity.ID, "intro") && unpinComplete
				}
				if activity.ResultMessageID > 0 && activity.ResultPinned {
					unpinComplete = unpinLotteryMessage(bot, chatID, activity.ResultMessageID, activity.ID, "result") && unpinComplete
				}
			} else if activity.IntroPinned || activity.ResultPinned {
				unpinComplete = false
			}
			if !unpinComplete {
				continue
			}

			res := storage.DB.Model(&model.LotteryActivity{}).
				Where("id = ? AND status IN ? AND claim_deadline_at IS NOT NULL AND claim_deadline_at <= ? AND pins_unpinned = ?", activity.ID, []string{lotteryStatusDrawn, lotteryStatusClosed}, now, false).
				Update("pins_unpinned", true)
			if res.Error != nil {
				log.Printf("⚠️ 标记抽奖置顶清理完成失败: activity=%d err=%s", activity.ID, textfmt.FormatPlainError(res.Error))
				continue
			}
			if res.RowsAffected == 0 {
				log.Printf("⚠️ 抽奖置顶清理完成标记未命中: activity=%d", activity.ID)
			}
		}
	}
}
