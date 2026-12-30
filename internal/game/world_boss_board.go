package game

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleJoinWorldBoss(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	event, err := getActiveWorldBossChecked()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		replyActivityEntry(bot, msg, "📜 当前没有开放中的世界Boss。")
		return
	}
	if err != nil {
		replyActivityEntry(bot, msg, "❌ 世界Boss状态读取失败，请稍后重试。")
		return
	}
	var user model.User
	if err := storage.DB.Where("telegram_id = ?", msg.From.ID).First(&user).Error; err != nil {
		replyActivityEntry(bot, msg, "❌ 账号档案读取失败，请稍后重试。")
		return
	}
	var existing model.WorldBossParticipant
	err = storage.DB.Where("boss_id = ? AND user_id = ?", event.BossID, msg.From.ID).First(&existing).Error
	if err == nil {
		if existing.AbsUserID != user.AbsUserID {
			replyActivityEntry(bot, msg, "⚠️ 本期已有参与记录，但账号绑定已变化，无法重新入场。请发送 `Boss明细` 查看记录。")
			return
		}
		replyActivityEntry(bot, msg, activityEntryAlreadyJoinedText(activityEntryBoss))
		return
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		replyActivityEntry(bot, msg, "❌ 参与记录读取失败，请稍后重试。")
		return
	}
	if !canJoinWorldBossAt(event, time.Now()) {
		replyActivityEntry(bot, msg, "⏳ 当前 Boss 已停止新道友加入，请等待下一场活动。")
		return
	}
	usable, err := storage.UserHasUsableLocalAbsAccountAt(user, time.Now())
	if err != nil || !usable {
		replyActivityEntry(bot, msg, "❌ 参加世界Boss需要有效且未暂停的 ABS 听书账号。")
		return
	}
	submitActivityEntry(bot, msg, model.ActivityEntryRequest{Kind: activityEntryBoss, EventID: event.BossID, UserID: msg.From.ID,
		AbsUserID: user.AbsUserID, DeadlineAt: worldBossJoinDeadline(event)})
}

func handleWorldBossStatus(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	event, eventErr := getActiveOrLatestWorldBossChecked()
	if errors.Is(eventErr, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, msg.Chat.ID, "📜 暂无世界Boss记录。\n\n开放时间：每周六、周日 `21:00 - 22:00`。")
		return
	}
	if eventErr != nil {
		log.Printf("⚠️ 世界Boss状态活动读取失败: user=%d err=%s", msg.From.ID, textfmt.FormatPlainError(eventErr))
		telegram.ReplyText(bot, msg.Chat.ID, "📜 世界Boss状态暂时读取失败，请稍后重试。")
		return
	}
	statusText := "进行中"
	if event.Status != "settled" && (event.Status == "settling" || event.ListeningCutoffAt != nil || (event.Status == "active" && !time.Now().Before(event.EndAt))) {
		statusText = "结算中"
	} else if event.Status == "active" && event.IsKilled {
		statusText = "已击杀，待结算"
	} else if event.Status == "settled" {
		if event.IsKilled {
			statusText = "已击杀"
		} else {
			statusText = "未击杀"
		}
	}

	telegram.ReplyText(bot, msg.Chat.ID, fmt.Sprintf(
		"🌑 **世界Boss状态**\n\nBoss：**%s**\n状态：`%s`\n血量：`%.2f/%d`\n有效门槛：最终伤害 `>= %.2f`\n参与人数：`%d`\n\n血量按实际参与人数动态调整：基础 `%d`，每人 `%d`，最低 `%d`，最高 `%d`。\n伤害 = 参与后 Boss 时段实际听书小时 × `%.0f` ×（1 + 修为加成 + 宗门科技），不计算白天净修为，无单人伤害上限。\n修为加成：按小境界进度递增，每个完整大境界 `+4%%`，最高 `+25%%`。\n开放时间：每周六、周日 `21:00 - 22:00`，最后 `%d` 分钟停止新道友加入。\n发送 `参加Boss` 加入，`Boss排行` 查看榜单。%s",
		textfmt.EscapeMarkdown(event.Name),
		statusText,
		event.CurrentHP,
		event.MaxHP,
		worldBossValidDamage,
		event.ParticipantCount,
		worldBossBaseHP,
		worldBossHPPerParticipant,
		worldBossMinHP,
		worldBossMaxHP,
		worldBossActualDamagePerHour,
		int(worldBossJoinCloseBeforeEnd.Minutes()),
		worldBossLiveRefreshNotice(event),
	))
}

func handleWorldBossRank(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	event, eventErr := getActiveOrLatestWorldBossChecked()
	if eventErr != nil && !errors.Is(eventErr, gorm.ErrRecordNotFound) {
		log.Printf("⚠️ 世界Boss排行活动读取失败: user=%d err=%s", msg.From.ID, textfmt.FormatPlainError(eventErr))
		telegram.ReplyText(bot, msg.Chat.ID, "📜 世界Boss排行暂时读取失败，请稍后重试。")
		return
	}
	if errors.Is(eventErr, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, msg.Chat.ID, "📜 暂无世界Boss记录。")
		return
	}
	participants, err := worldBossTopParticipants(event.BossID, 10)
	if err != nil {
		log.Printf("⚠️ 世界Boss排行读取失败: boss=%s err=%s", textfmt.FormatPlainValue(event.BossID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, msg.Chat.ID, "📜 世界Boss排行暂时读取失败，请稍后重试。")
		return
	}

	if len(participants) == 0 {
		telegram.ReplyText(bot, msg.Chat.ID, "📜 当前世界Boss暂无参与者。"+worldBossLiveRefreshNotice(event))
		return
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("🏆 <b>世界Boss伤害榜 · %s</b>\n\n", html.EscapeString(event.Name)))

	b.WriteString(worldBossRows(participants))
	b.WriteString("\n发送 <code>Boss明细</code> 查看本人的听书时长与伤害。\n")
	b.WriteString(worldBossLiveRefreshNotice(event))
	telegram.ReplyHTML(bot, msg.Chat.ID, b.String())
}

func sendWorldBossSettlement(bot *tgbotapi.BotAPI, event model.WorldBossEvent, killed bool, totalDamage float64) {
	var rankText strings.Builder
	participants, err := worldBossTopParticipants(event.BossID, 10)
	if err != nil {
		log.Printf("⚠️ 世界Boss结算排行读取失败: boss=%s err=%s", textfmt.FormatPlainValue(event.BossID), textfmt.FormatPlainError(err))
		rankText.WriteString("排行读取失败，请稍后发送 <code>Boss排行</code> 查看。\n")
	} else {
		rankText.WriteString(worldBossRows(participants))
		if rankText.Len() == 0 {
			rankText.WriteString("本期暂无有效参与记录。\n")
		}
	}

	resultText := "未能击杀"
	rewardText := "有效参与者贡献 +1，前三名另加 3 / 2 / 1。\n本期无积分、红包和奖池注入。"
	if killed {
		resultText = "击杀成功"
		// 天道奖池 +10 已在 grantWorldBossRewards 的结算事务内完成注入，
		// 此处不再重复注入，避免重发结算消息时二次注水。
		var validCount int64
		if err := storage.DB.Model(&model.WorldBossParticipant{}).
			Where("boss_id = ? AND damage >= ? AND is_rewarded = ?", event.BossID, worldBossValidDamage, true).
			Count(&validCount).Error; err != nil {
			log.Printf("世界Boss有效奖励人数读取失败: %v", err)
			rewardText = "奖励已结算，人数暂不可用。"
		} else if validCount == 0 {
			rewardText = "本期无人达到有效奖励门槛（伤害 ≥ 3）\n不发放个人积分、宗门贡献和声望\n不生成 Boss 红包 · 天道奖池 <code>+10</code>"
		} else {
			rewardText = fmt.Sprintf("有效参与 %d 人 · 天道奖池 +10\n按伤害占比分配积分 %s · 贡献 %s · 声望 6\n🧧 <b>%s 积分 / %d 份</b> · 有效参与者发送 <code>抢</code>", validCount, textfmt.Number(validCount+12), textfmt.Number(validCount*3+43), textfmt.Number(validCount*worldBossRedPacketPointsPerPerson), validCount)
		}
	}

	notice := fmt.Sprintf(
		"🌑 <b>世界Boss结算 · %s</b>\n%s · 总伤害 <b>%.2f/%d</b>\n\n%s\n\n"+
			"🏆 <b>伤害前十</b>\n%s\n发送 <code>Boss明细</code> 查看个人奖励",
		html.EscapeString(event.Name),
		resultText,
		totalDamage,
		event.MaxHP,
		rewardText,
		rankText.String(),
	)

	targetChatID := event.ChatID
	if targetChatID == 0 {
		if config.AppConfig != nil {
			targetChatID = config.AppConfig.NoticeGroupID
		}
	}
	if targetChatID != 0 {
		telegram.ReplyHTML(bot, targetChatID, notice)
	}
}

func renderWorldBossLiveBoard(event model.WorldBossEvent) string {
	participants, participantsErr := worldBossTopParticipants(event.BossID, 10)
	if participantsErr != nil {
		log.Printf("⚠️ 世界Boss实时战榜排行读取失败: boss=%s err=%s", textfmt.FormatPlainValue(event.BossID), textfmt.FormatPlainError(participantsErr))
	}

	statusText := "进行中"
	if event.Status == "settling" {
		statusText = "结算中"
	} else if event.Status == "settled" {
		if event.IsKilled {
			statusText = "已击杀"
		} else {
			statusText = "未击杀"
		}
	} else if event.IsKilled {
		statusText = "已击杀，结算中"
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf(
		"🌑 <b>世界 Boss 实时战榜 · %s</b> · %s\n血量 <b>%.2f/%d</b> · %d 人参战\n每小时实听 %.0f 基础伤害，另计修为和宗门科技\n\n",
		html.EscapeString(event.Name),
		statusText,
		event.CurrentHP,
		event.MaxHP,
		event.ParticipantCount,
		worldBossActualDamagePerHour,
	))

	if participantsErr != nil {
		b.WriteString("排行读取失败，请稍后发送 <code>Boss排行</code> 查看。\n")
		b.WriteString(worldBossLiveRefreshNotice(event))
		return b.String()
	}
	if len(participants) == 0 {
		b.WriteString("暂无道友参战。\n")
		b.WriteString(worldBossLiveRefreshNotice(event))
		return b.String()
	}

	b.WriteString(worldBossRows(participants))
	b.WriteString(worldBossLiveRefreshNotice(event))
	return b.String()
}

func worldBossRows(participants []model.WorldBossParticipant) string {
	sects := boardSectLabels(participants, func(p model.WorldBossParticipant) int64 { return p.UserID })
	var b strings.Builder
	for i, p := range participants {
		fmt.Fprintf(&b, "%s\n　└ 伤害：<code>%.2f</code> · 实听 %.0f 分",
			rankPlayerHTML(i+1, p.UserID, p.UserName, sects.label(p.UserID)), preciseWorldBossDamage(p), p.DeltaHours*60)
		if p.Multiplier > 0 {
			fmt.Fprintf(&b, " · ×%.2f", p.Multiplier)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func worldBossTopParticipants(bossID string, limit int) ([]model.WorldBossParticipant, error) {
	var participants []model.WorldBossParticipant
	if strings.TrimSpace(bossID) == "" {
		return participants, fmt.Errorf("WORLD_BOSS_ID_EMPTY")
	}
	query := storage.DB.Where("boss_id = ?", bossID).Order(worldBossRankOrder)
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&participants).Error; err != nil {
		return nil, err
	}
	names := storage.LoadGroupNames(storage.DB, participants, func(participant model.WorldBossParticipant) int64 { return participant.UserID })
	for index := range participants {
		participant := &participants[index]
		participant.UserName = names.Or(participant.UserID, participant.UserName)
	}
	return participants, nil
}

func ensureWorldBossLiveBoard(bot *tgbotapi.BotAPI, event model.WorldBossEvent) {
	if bot == nil || event.ChatID == 0 || event.BossID == "" {
		return
	}

	bossID := event.BossID
	if telegram.EnqueueTelegramAsync(telegram.TelegramAsyncJob{
		Kind:        "world_boss_live_board",
		DedupeKey:   "world_boss_live_board:" + bossID,
		Priority:    telegram.TelegramAsyncPriorityLow,
		MaxAttempts: 1,
		Send: func() error {
			return ensureWorldBossLiveBoardSync(bot, bossID)
		},
	}) {
		return
	}

	log.Printf("⚠️ 世界Boss实时战榜异步入队失败，改为同步刷新: boss=%s", textfmt.FormatPlainValue(bossID))
	if err := ensureWorldBossLiveBoardSync(bot, bossID); err != nil {
		log.Printf("⚠️ 世界Boss实时战榜同步刷新失败: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatTelegramSendError(err))
	}
}

func ensureWorldBossLiveBoardSync(bot *tgbotapi.BotAPI, bossID string) error {
	if bot == nil || bossID == "" {
		return nil
	}

	var event model.WorldBossEvent
	if err := storage.DB.Where("boss_id = ?", bossID).First(&event).Error; err != nil {
		log.Printf("⚠️ 世界Boss实时战榜读取事件失败: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatPlainError(err))
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if event.ChatID == 0 {
		return nil
	}

	text := renderWorldBossLiveBoard(event)
	if event.BoardChatID != 0 && event.BoardMessageID != 0 {
		edit := tgbotapi.NewEditMessageText(event.BoardChatID, event.BoardMessageID, text)
		edit.ParseMode = tgbotapi.ModeHTML
		if _, err := bot.Send(telegram.PrepareCopyable(edit)); err == nil {
			return nil
		} else if telegram.IsTelegramMessageNotModifiedError(err) {
			return nil
		} else if !telegram.IsTelegramMessageUnavailableForEdit(err) {
			log.Printf("⚠️ 世界Boss实时战榜编辑失败，保留原消息: boss=%s err=%s", textfmt.FormatPlainValue(event.BossID), textfmt.FormatTelegramSendError(err))
			return err
		} else {
			log.Printf("⚠️ 世界Boss实时战榜编辑失败，将重发: boss=%s chat=%d message=%d err=%s", textfmt.FormatPlainValue(event.BossID), event.BoardChatID, event.BoardMessageID, textfmt.FormatTelegramSendError(err))
		}
	}

	msg := telegram.NewHTMLMessage(event.ChatID, text)
	sentMsg, err := telegram.SendNoAutoDelete(bot, msg)
	if err != nil {
		log.Printf("⚠️ 世界Boss实时战榜发送失败: boss=%s chat=%d err=%s", textfmt.FormatPlainValue(event.BossID), event.ChatID, textfmt.FormatTelegramSendError(err))
		return err
	}

	res := storage.DB.Model(&model.WorldBossEvent{}).
		Where("boss_id = ?", event.BossID).
		Updates(map[string]interface{}{
			"board_chat_id":    sentMsg.Chat.ID,
			"board_message_id": sentMsg.MessageID,
		})
	if res.Error != nil {
		log.Printf("⚠️ 世界Boss实时战榜消息ID记录失败: boss=%s chat=%d message=%d err=%s", textfmt.FormatPlainValue(event.BossID), sentMsg.Chat.ID, sentMsg.MessageID, textfmt.FormatPlainError(res.Error))
	} else if res.RowsAffected == 0 {
		log.Printf("⚠️ 世界Boss实时战榜消息ID记录未命中: boss=%s chat=%d message=%d", textfmt.FormatPlainValue(event.BossID), sentMsg.Chat.ID, sentMsg.MessageID)
	}
	return nil
}
