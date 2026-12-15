package activity

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/announcements"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func createLotteryActivityFromSession(msg *tgbotapi.Message, session *telegram.SessionState) (uint, error) {
	specs, err := parseLotteryPrizeSpecs(session.GetTemp("lottery_prizes"))
	if err != nil {
		return 0, err
	}

	for i := range specs {
		if specs[i].PrizeType != lotteryPrizeCustomCode {
			continue
		}
		specs[i].SecretEncrypted, err = encryptLotteryCustomCode(specs[i].SecretValue)
		if err != nil {
			return 0, fmt.Errorf("自定义卡密加密失败")
		}
		specs[i].SecretValue = ""
	}

	mode := session.GetTemp("lottery_mode")
	entryCost, err := parseLotterySessionInt(session, "lottery_entry_cost", 0, 10000)
	if err != nil {
		return 0, err
	}

	activity := model.LotteryActivity{
		Title:       session.GetTemp("lottery_title"),
		Mode:        mode,
		Status:      lotteryStatusActive,
		CreatedByID: msg.From.ID,
		CreatedBy:   textfmt.GetTelegramDisplayName(msg.From),
		EntryCost:   entryCost,
	}

	if mode == lotteryModeCount {
		limit, err := parseLotterySessionInt(session, "lottery_limit", 2, 100000)
		if err != nil {
			return 0, err
		}
		activity.ParticipantLimit = limit
	} else if mode == lotteryModeTime {
		drawAt, err := parseLotterySessionUnixTime(session, "lottery_draw_at", time.Now())
		if err != nil {
			return 0, err
		}
		activity.DrawAt = &drawAt
	} else {
		return 0, fmt.Errorf("开奖模式异常")
	}

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := createLotteryActivityInTx(tx, &activity); err != nil {
			return err
		}
		for _, spec := range specs {
			if err := createLotteryPrizeInTx(tx, &model.LotteryPrize{
				ActivityID:      activity.ID,
				PrizeType:       spec.PrizeType,
				Amount:          spec.Amount,
				Quantity:        spec.Quantity,
				DisplayName:     spec.DisplayName,
				SecretEncrypted: spec.SecretEncrypted,
			}); err != nil {
				return err
			}
		}
		if err := storage.WriteAuditLogInTx(tx, msg.From.ID, "CREATE_LOTTERY", fmt.Sprintf("%d", activity.ID), 0, fmt.Sprintf("超级管理员创建积分抽奖活动，标题：%s", textfmt.FormatPlainValue(activity.Title))); err != nil {
			return err
		}
		return queueLotteryIntro(tx, activity)
	})
	if err != nil {
		return 0, err
	}
	return activity.ID, nil
}

func showActiveLotteries(bot *tgbotapi.BotAPI, chatID int64) {
	showLotteryList(bot, chatID, false)
}

func showLotteryList(bot *tgbotapi.BotAPI, chatID int64, showIDs bool) {
	var activities []model.LotteryActivity
	if err := storage.DB.Where("status IN ?", []string{lotteryStatusActive, lotteryStatusDrawn}).
		Order("id desc").
		Limit(20).
		Find(&activities).Error; err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询抽奖活动失败，请稍后再试。")
		return
	}
	if len(activities) == 0 {
		telegram.SendPlainText(bot, chatID, "当前没有可参与或可领奖的积分抽奖。")
		return
	}

	var rows [][]tgbotapi.InlineKeyboardButton
	var b strings.Builder
	b.WriteString("🎲 积分抽奖活动\n领奖规则：开奖后 24 小时内点击「领取奖励」按钮私聊领取；逾期未领取自动失效。\n\n")
	for _, activity := range activities {
		participantCount, participantErr := countLotteryParticipants(activity.ID)
		statusText := lotteryStatusText(activity.Status)
		if showIDs {
			b.WriteString(fmt.Sprintf("#%d ", activity.ID))
		}
		b.WriteString(textfmt.LotteryDisplayText(activity.Title, 80, "-") + "\n")
		b.WriteString(fmt.Sprintf("状态：%s\n", statusText))
		if activity.Status == lotteryStatusActive {
			if activity.Mode == lotteryModeCount {
				if participantErr != nil {
					b.WriteString("进度：读取失败\n")
				} else {
					b.WriteString(fmt.Sprintf("进度：%d/%d 人\n", participantCount, activity.ParticipantLimit))
				}
			} else if activity.DrawAt != nil {
				b.WriteString(fmt.Sprintf("开奖时间：%s\n", activity.DrawAt.Format("2006-01-02 15:04")))
			}
			b.WriteString("参与：点击下方对应活动按钮\n\n")
			rows = append(rows, lotteryLinkRow(bot, "参与抽奖："+textfmt.LotteryDisplayText(activity.Title, 40, "抽奖"), fmt.Sprintf("lottery_%d", activity.ID)))
		} else {
			b.WriteString("已开奖：中奖者请点击「领取奖励」按钮私聊领取。\n领奖截止：" + formatLotteryClaimDeadline(activity) + "\n逾期未领取自动失效。\n\n")
		}
	}
	rows = append(rows, lotteryLinkRow(bot, "领取奖励", "lottery_claim"))
	m := tgbotapi.NewMessage(chatID, b.String())
	m.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)
	_, _ = telegram.SendAutoDelete(bot, m)
}

func announceLotteryCreated(bot *tgbotapi.BotAPI, adminChatID int64, activityID uint) {
	var snapshot model.LotteryActivity
	if err := storage.DB.First(&snapshot, activityID).Error; err != nil {
		telegram.SendPlainText(bot, adminChatID, "抽奖已创建，公告读取失败。")
		return
	}
	if snapshot.AnnounceIsChannel {
		return
	}

	if snapshot.AnnounceChatID == 0 {
		telegram.SendPlainText(bot, adminChatID, "⚠️ 抽奖已创建，但未配置 NOTICE_GROUP_ID，无法自动发布到群内。")
		return
	}

	var activity model.LotteryActivity
	if err := storage.DB.First(&activity, activityID).Error; err != nil {
		telegram.SendPlainText(bot, adminChatID, "⚠️ 抽奖已创建，但读取活动信息失败，无法自动发布到群内。")
		return
	}

	var prizes []model.LotteryPrize
	if err := storage.DB.Where("activity_id = ? AND deleted_at IS NULL", activityID).Order("id asc").Find(&prizes).Error; err != nil {
		telegram.SendPlainText(bot, adminChatID, "⚠️ 抽奖已创建，但读取奖品信息失败，无法自动发布到群内。")
		return
	}

	ruleText := ""
	if activity.Mode == lotteryModeCount {
		ruleText = fmt.Sprintf("满 %d 人自动开奖", activity.ParticipantLimit)
	} else if activity.DrawAt != nil {
		ruleText = "开奖时间：" + activity.DrawAt.Format("2006-01-02 15:04:05")
	} else {
		ruleText = "定时开奖"
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("🎲 积分抽奖开启：%s\n\n", textfmt.LotteryDisplayText(activity.Title, 80, "-")))
	b.WriteString("规则：" + ruleText + "\n")
	b.WriteString(fmt.Sprintf("参与消耗：%d 积分\n", activity.EntryCost))
	if activity.EntryCost > 0 {
		b.WriteString("天道奖池：本期总参与积分的 10%\n")
	}
	b.WriteString("领奖期限：开奖后 24 小时\n\n")
	b.WriteString("奖品：\n")
	lines := make([]string, 0, len(prizes))
	for _, prize := range prizes {
		lines = append(lines, fmt.Sprintf("- %s x %d\n", textfmt.LotteryDisplayText(prize.DisplayName, 80, "-"), prize.Quantity))
	}
	body := lotterySummaryBody(b.String(), lines, "\n点击「参与抽奖」进入 Bot 查看完整奖品，确认后才扣分报名。", false)

	if telegram.EnqueueTelegramAsync(telegram.TelegramAsyncJob{
		Kind:        "lottery_intro_announce",
		DedupeKey:   fmt.Sprintf("lottery_intro:%d", activityID),
		Priority:    telegram.TelegramAsyncPriorityNormal,
		MaxAttempts: 1,
		Send: func() error {
			return sendLotteryIntroAnnouncementSync(bot, adminChatID, activityID, snapshot.AnnounceChatID, body)
		},
	}) {
		return
	}

	log.Printf("⚠️ 抽奖创建群内公告异步入队失败，改为同步发送: activity=%d chat=%d", activityID, snapshot.AnnounceChatID)
	if err := sendLotteryIntroAnnouncementSync(bot, adminChatID, activityID, snapshot.AnnounceChatID, body); err != nil {
		log.Printf("⚠️ 抽奖创建群内公告同步发送失败: activity=%d chat=%d err=%s", activityID, snapshot.AnnounceChatID, textfmt.FormatTelegramSendError(err))
	}
}

func sendLotteryIntroAnnouncementSync(bot *tgbotapi.BotAPI, adminChatID int64, activityID uint, targetChatID int64, body announcements.MessageBody) error {
	message := tgbotapi.NewMessage(targetChatID, body.Text)
	message.Entities = body.Entities
	sentMsg, err := sendLotteryButtonMessage(bot, message, "参与抽奖", fmt.Sprintf("lottery_%d", activityID))
	if err != nil {
		log.Printf("⚠️ 抽奖创建群内公告发送失败: activity=%d chat=%d err=%s", activityID, targetChatID, textfmt.FormatTelegramSendError(err))
		if adminChatID != 0 {
			telegram.SendPlainText(bot, adminChatID, "⚠️ 抽奖已创建，但群内公告发送失败，请检查 Bot 群权限。")
		}
		return err
	}

	introPinned := pinLotteryMessage(bot, targetChatID, sentMsg.MessageID, activityID, "intro")
	res := storage.DB.Model(&model.LotteryActivity{}).
		Where("id = ?", activityID).
		Updates(map[string]interface{}{
			"announce_chat_id": targetChatID,
			"intro_message_id": sentMsg.MessageID,
			"intro_pinned":     introPinned,
		})
	if res.Error != nil {
		err := res.Error
		log.Printf("⚠️ 抽奖公告群记录失败: activity=%d chat=%d err=%s", activityID, targetChatID, textfmt.FormatPlainError(err))
	}
	if res.Error == nil && res.RowsAffected == 0 {
		log.Printf("lottery intro announcement record update missed: activity=%d chat=%d message=%d", activityID, targetChatID, sentMsg.MessageID)
	}
	return nil
}

func joinLotteryByID(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, id uint) {
	sourceChatID := int64(0)
	if !msg.Chat.IsPrivate() {
		sourceChatID = msg.Chat.ID
	}
	joinedCount, shouldDraw, err := joinLotteryActivity(id, msg.From, sourceChatID)
	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, lotteryJoinErrorText(err))
		return
	}

	successText := fmt.Sprintf("✅ 已成功参与%s，当前已成功参与 %d 人。", lotteryUserActivityLabel(id), joinedCount)
	if !msg.Chat.IsPrivate() {
		sendLotteryReplyPlainText(bot, msg, successText)
	} else {
		telegram.SendPlainText(bot, msg.Chat.ID, successText)
	}
	if shouldDraw {
		go func() {
			if err := drawLotteryActivity(bot, uint(id), "participant_limit", 0); err != nil {
				log.Printf("⚠️ 满人抽奖自动开奖失败: activity=%d err=%s", id, textfmt.FormatPlainError(err))
				telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 满人抽奖 #%d 自动开奖失败：%s", id, textfmt.FormatPlainError(err)))
			}
		}()
	}
}

func joinLotteryActivity(activityID uint, tgUser *tgbotapi.User, sourceChatID int64) (int64, bool, error) {
	if tgUser == nil {
		return 0, false, storage.ErrUserNotFound
	}

	now := time.Now()
	userID := tgUser.ID
	userName := textfmt.GetTelegramDisplayName(tgUser)
	var joinedCount int64
	shouldDraw := false

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var txJoinedCount int64
		txShouldDraw := false
		var activity model.LotteryActivity
		if err := tx.Where("id = ? AND status = ?", activityID, lotteryStatusActive).First(&activity).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrLotteryNotActive
			}
			return err
		}

		if activity.Mode == lotteryModeTime && activity.DrawAt != nil && !now.Before(*activity.DrawAt) {
			return storage.ErrLotteryWaitingDraw
		}

		if sourceChatID != 0 && activity.AnnounceChatID == 0 {
			res := tx.Model(&model.LotteryActivity{}).
				Where("id = ? AND status = ? AND announce_chat_id = 0", activityID, lotteryStatusActive).
				Update("announce_chat_id", sourceChatID)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				var current model.LotteryActivity
				if err := tx.Select("id", "status", "announce_chat_id").First(&current, activityID).Error; err != nil {
					return err
				}
				if current.Status != lotteryStatusActive {
					return storage.ErrLotteryNotActive
				}
				if current.AnnounceChatID == 0 {
					return fmt.Errorf("LOTTERY_JOIN_ANNOUNCE_CHAT_UPDATE_MISSED")
				}
			}
		}

		var existingUser model.User
		if err := tx.Where("telegram_id = ?", userID).First(&existingUser).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			existingUser = model.User{
				TelegramID: userID,
				Username:   lotteryUniqueUsername(tgUser),
				AbsUserID:  "",
				Points:     0,
			}
			if err := createLotteryLocalUserIfMissingInTx(tx, &existingUser); err != nil {
				return err
			}
		}

		if activity.Mode == lotteryModeCount {
			var currentCount int64
			if err := tx.Model(&model.LotteryParticipant{}).
				Where("activity_id = ? AND deleted_at IS NULL", activityID).
				Count(&currentCount).Error; err != nil {
				return err
			}
			if currentCount >= int64(activity.ParticipantLimit) {
				return storage.ErrLotteryFull
			}
		}

		participant := model.LotteryParticipant{
			ActivityID: activityID,
			UserID:     userID,
			UserName:   userName,
			JoinedAt:   now,
			EntryCost:  activity.EntryCost,
		}
		if err := createLotteryParticipantInTx(tx, &participant); err != nil {
			return err
		}

		if activity.EntryCost > 0 {
			if err := storage.ApplyPointDeltaInTx(
				tx,
				userID,
				-activity.EntryCost,
				"lottery_entry_cost",
				fmt.Sprintf("参与积分抽奖《%s》，消耗 %d 积分", lotteryPointDescriptionTitle(activity.Title), activity.EntryCost),
				"lottery",
				fmt.Sprintf("%d", activity.ID),
			); err != nil {
				return err
			}
		}

		if err := tx.Model(&model.LotteryParticipant{}).
			Where("activity_id = ? AND deleted_at IS NULL", activityID).
			Count(&txJoinedCount).Error; err != nil {
			return err
		}
		if activity.Mode == lotteryModeCount && txJoinedCount > int64(activity.ParticipantLimit) {
			return storage.ErrLotteryFull
		}

		txShouldDraw = activity.Mode == lotteryModeCount && txJoinedCount >= int64(activity.ParticipantLimit)
		joinedCount = txJoinedCount
		shouldDraw = txShouldDraw
		return nil
	})

	if err != nil {
		return 0, false, err
	}
	return joinedCount, shouldDraw, nil
}

func lotteryUniqueUsername(tgUser *tgbotapi.User) string {
	if tgUser == nil {
		return "tg_unknown"
	}
	if strings.TrimSpace(tgUser.UserName) != "" {
		return strings.TrimSpace(tgUser.UserName)
	}
	return fmt.Sprintf("tg_%d", tgUser.ID)
}

func lotteryJoinErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrLotteryNotActive):
		return "LOTTERY_NOT_ACTIVE"
	case errors.Is(err, storage.ErrLotteryWaitingDraw):
		return "LOTTERY_WAITING_DRAW"
	case errors.Is(err, storage.ErrLotteryFull):
		return "LOTTERY_FULL"
	case errors.Is(err, storage.ErrLotteryAlreadyJoined):
		return "ALREADY_JOINED"
	case errors.Is(err, storage.ErrPointsNotEnough):
		return "POINTS_NOT_ENOUGH"
	case errors.Is(err, storage.ErrUserNotFound):
		return "USER_NOT_FOUND"
	case err != nil:
		return storage.FallbackBusinessErrorCode(err)
	default:
		return ""
	}
}

func lotteryJoinErrorText(err error) string {
	if err == nil {
		return ""
	}
	switch lotteryJoinErrorCode(err) {
	case "LOTTERY_NOT_ACTIVE":
		return "❌ 该抽奖不存在或已不可参与。"
	case "LOTTERY_WAITING_DRAW":
		return "⏳ 该抽奖已到开奖时间，正在等待系统开奖。"
	case "LOTTERY_FULL":
		return "❌ 该抽奖人数已满，正在等待开奖。"
	case "ALREADY_JOINED":
		return "你已经参与过这个抽奖了。"
	case "POINTS_NOT_ENOUGH":
		return "❌ 你的积分不足，无法参与本次抽奖。"
	default:
		log.Printf("⚠️ 参与抽奖失败: err=%s", textfmt.FormatPlainError(err))
		return "❌ 参与抽奖失败，请稍后再试。"
	}
}
