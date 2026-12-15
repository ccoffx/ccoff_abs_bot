package game

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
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

// sendSectSecretRealmSettlement returns the chat notified successfully, or zero.
func sendSectSecretRealmSettlement(bot *tgbotapi.BotAPI, event model.SectSecretRealmEvent, fallbackChatID int64) int64 {
	var sect model.Sect
	if err := storage.DB.Where("id = ?", event.SectID).First(&sect).Error; err != nil {
		log.Printf("⚠️ 宗门秘境结算公告读取宗门失败: realm=%s sect=%d err=%s", textfmt.FormatPlainValue(event.RealmID), event.SectID, textfmt.FormatPlainError(err))
	}

	participants, participantsErr := sectSecretRealmTopParticipants(event.RealmID, 10)
	if participantsErr != nil {
		log.Printf("⚠️ 宗门秘境结算排行读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(participantsErr))
	}

	var rankText strings.Builder
	if participantsErr != nil {
		rankText.WriteString("排行读取失败，请稍后发送 <code>宗门秘境排行</code> 查看。\n")
	} else if len(participants) == 0 {
		rankText.WriteString("本次暂无有效参与记录。\n")
	} else {
		for i, p := range participants {
			dropText := sectSecretRealmDropHTML(p.RewardDropItem, p.RewardDropQuantity)
			rankText.WriteString(fmt.Sprintf(
				"%d. %s %s 新增 <code>%.1f</code> 小时，积分 +<code>%d</code>，贡献 +<code>%d</code>，声望 +<code>%d</code>，境界加成：积分 +<code>%d</code>，贡献/声望 +<code>%d/%d%%</code>，护道 +<code>%d%%</code>，掉落 %s\n",
				i+1,
				textfmt.TelegramNameHTML(p.UserID, p.UserName),
				sectSecretRealmRealmHTML(p.MajorRealm, p.MinorRealm),
				p.DeltaHours,
				p.RewardPoints,
				p.RewardContribution,
				p.RewardPrestige,
				p.PointBonusPercent,
				p.ContributionBonusPercent,
				p.PrestigeBonusPercent,
				p.GuardianBonusPercent,
				dropText,
			))
		}
	}

	var updatedEvent model.SectSecretRealmEvent
	if err := storage.DB.Where("realm_id = ?", event.RealmID).First(&updatedEvent).Error; err != nil {
		log.Printf("⚠️ 宗门秘境结算公告读取事件失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		updatedEvent = event
	}
	profile, err := sectSecretRealmProfileFromSnapshotChecked(updatedEvent.ProfileKey, updatedEvent.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境结算公告配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		return 0
	}
	guardianText := sectSecretRealmGuardianSummaryHTML(updatedEvent)

	notice := fmt.Sprintf(
		"🏯 <b>【宗门秘境结算】</b> 🏯\n\n"+
			"宗门：<b>%s</b>\n"+
			"秘境：<b>%s</b>\n"+
			"档位：<code>%s</code>\n"+
			"%s"+
			"参与人数：<code>%d</code>\n"+
			"累计新增净修为：<code>%.1f</code> 小时\n\n"+
			"发放积分：<code>%d</code>\n"+
			"发放贡献：<code>%d</code>\n"+
			"发放声望：<code>%d</code>\n"+
			"发放掉落：<code>%d</code> 件\n\n"+
			"🏆 <b>秘境排行 Top 10</b>\n%s",
		html.EscapeString(sect.Name),
		html.EscapeString(updatedEvent.Name),
		html.EscapeString(profile.Name),
		guardianText,
		updatedEvent.ParticipantCount,
		updatedEvent.TotalDeltaHours,
		updatedEvent.TotalRewardPoints,
		updatedEvent.TotalRewardContribution,
		updatedEvent.TotalRewardPrestige,
		updatedEvent.TotalRewardDrops,
		rankText.String(),
	)

	targetChatID := config.AppConfig.NoticeGroupID
	if targetChatID == 0 {
		targetChatID = fallbackChatID
	}
	if targetChatID != 0 {
		msg := telegram.NewHTMLMessage(targetChatID, notice)
		if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
			log.Printf("宗门秘境结算公告发送失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatTelegramSendError(err))
			return 0
		}
		return targetChatID
	}
	return 0
}

func renderSectSecretRealmLiveBoard(event model.SectSecretRealmEvent) string {
	var sect model.Sect
	if err := storage.DB.Where("id = ?", event.SectID).First(&sect).Error; err != nil {
		log.Printf("⚠️ 宗门秘境实时榜读取宗门失败: realm=%s sect=%d err=%s", textfmt.FormatPlainValue(event.RealmID), event.SectID, textfmt.FormatPlainError(err))
	}

	participants, participantsErr := sectSecretRealmTopParticipants(event.RealmID, 10)
	if participantsErr != nil {
		log.Printf("⚠️ 宗门秘境实时榜排行读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(participantsErr))
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境实时榜配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		return "❌ 秘境配置快照读取失败，请联系管理员处理。"
	}
	statusText := "进行中"
	if event.Status == "settling" {
		statusText = "结算中"
	} else if event.Status == "settled" {
		statusText = "已结算"
	}
	remaining := int(time.Until(event.EndAt).Minutes())
	if remaining < 0 {
		remaining = 0
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf(
		"🏯 <b>宗门秘境实时榜</b>\n\n宗门：<b>%s</b>\n秘境：<b>%s</b>\n档位：<code>%s</code>\n状态：<code>%s</code>\n剩余：<code>%d</code> 分钟\n参与人数：<code>%d</code>\n累计秘境净修为：<code>%.2f</code> 小时\n预计奖励：积分 +<code>%d</code> / 贡献 +<code>%d</code> / 声望 +<code>%d</code>\n%s\n",
		html.EscapeString(sect.Name),
		html.EscapeString(event.Name),
		html.EscapeString(profile.Name),
		statusText,
		remaining,
		event.ParticipantCount,
		event.TotalDeltaHours,
		event.TotalRewardPoints,
		event.TotalRewardContribution,
		event.TotalRewardPrestige,
		sectSecretRealmGuardianSummaryHTML(event),
	))

	if participantsErr != nil {
		b.WriteString("排行读取失败，请稍后发送 <code>宗门秘境排行</code> 查看。\n")
	} else if len(participants) == 0 {
		b.WriteString("暂无道友进入秘境。\n")
	} else {
		b.WriteString("🏆 <b>实时排行 Top 10</b>\n")
		for i, p := range participants {
			b.WriteString(fmt.Sprintf(
				"%d. %s %s 秘境净修为 <code>%.2f</code>h，实听 <code>%.0f</code>分，预计积分 +<code>%d</code>\n",
				i+1,
				textfmt.TelegramNameHTML(p.UserID, p.UserName),
				sectSecretRealmRealmHTML(p.MajorRealm, p.MinorRealm),
				p.DeltaHours,
				p.RawDeltaSeconds/60,
				p.RewardPoints,
			))
		}
	}

	b.WriteString(sectSecretRealmLiveRefreshNotice(event))
	return b.String()
}

func sectSecretRealmTopParticipants(realmID string, limit int) ([]model.SectSecretRealmParticipant, error) {
	var participants []model.SectSecretRealmParticipant
	if strings.TrimSpace(realmID) == "" {
		return participants, fmt.Errorf("SECT_SECRET_REALM_ID_EMPTY")
	}
	query := storage.DB.Where("realm_id = ?", realmID).Order(sectSecretRealmRankOrder)
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&participants).Error; err != nil {
		return nil, err
	}
	names := storage.LoadGroupNames(storage.DB, participants, func(participant model.SectSecretRealmParticipant) int64 { return participant.UserID })
	for index := range participants {
		participant := &participants[index]
		participant.UserName = names.Or(participant.UserID, participant.UserName)
	}
	return participants, nil
}

func ensureSectSecretRealmLiveBoard(bot *tgbotapi.BotAPI, event model.SectSecretRealmEvent) {
	if bot == nil || event.RealmID == "" {
		return
	}
	realmID := event.RealmID
	if telegram.EnqueueTelegramAsync(telegram.TelegramAsyncJob{
		Kind:        "sect_secret_realm_live_board",
		DedupeKey:   "sect_secret_realm_live_board:" + realmID,
		Priority:    telegram.TelegramAsyncPriorityLow,
		MaxAttempts: 1,
		Send: func() error {
			return ensureSectSecretRealmLiveBoardSync(bot, realmID)
		},
	}) {
		return
	}

	log.Printf("⚠️ 宗门秘境实时榜异步入队失败，改为同步刷新: realm=%s", textfmt.FormatPlainValue(realmID))
	if err := ensureSectSecretRealmLiveBoardSync(bot, realmID); err != nil {
		log.Printf("⚠️ 宗门秘境实时榜同步刷新失败: realm=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatTelegramSendError(err))
	}
}

func ensureSectSecretRealmLiveBoardSync(bot *tgbotapi.BotAPI, realmID string) error {
	if bot == nil || realmID == "" {
		return nil
	}
	var event model.SectSecretRealmEvent
	if err := storage.DB.Where("realm_id = ?", realmID).First(&event).Error; err != nil {
		log.Printf("⚠️ 宗门秘境实时榜读取事件失败: realm=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainError(err))
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	targetChatID := event.ChatID
	if targetChatID == 0 {
		targetChatID = config.AppConfig.NoticeGroupID
	}
	if targetChatID == 0 {
		return nil
	}

	text := renderSectSecretRealmLiveBoard(event)
	if event.BoardChatID != 0 && event.BoardMessageID != 0 {
		edit := tgbotapi.NewEditMessageText(event.BoardChatID, event.BoardMessageID, text)
		edit.ParseMode = tgbotapi.ModeHTML
		if _, err := bot.Send(telegram.PrepareCopyable(edit)); err == nil {
			return nil
		} else if telegram.IsTelegramMessageNotModifiedError(err) {
			return nil
		} else if !telegram.IsTelegramMessageUnavailableForEdit(err) {
			log.Printf("⚠️ 宗门秘境实时榜编辑失败，保留原消息: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatTelegramSendError(err))
			return err
		} else {
			log.Printf("⚠️ 宗门秘境实时榜编辑失败，将重发: realm=%s chat=%d message=%d err=%s", textfmt.FormatPlainValue(event.RealmID), event.BoardChatID, event.BoardMessageID, textfmt.FormatTelegramSendError(err))
		}
	}

	msg := telegram.NewHTMLMessage(targetChatID, text)
	sentMsg, err := telegram.SendNoAutoDelete(bot, msg)
	if err != nil {
		log.Printf("⚠️ 宗门秘境实时榜发送失败: realm=%s chat=%d err=%s", textfmt.FormatPlainValue(event.RealmID), targetChatID, textfmt.FormatTelegramSendError(err))
		return err
	}

	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("realm_id = ?", event.RealmID).
		Updates(map[string]interface{}{
			"board_chat_id":    sentMsg.Chat.ID,
			"board_message_id": sentMsg.MessageID,
		})
	err = res.Error
	if res.Error != nil {
		log.Printf("⚠️ 宗门秘境实时榜消息ID记录失败: realm=%s chat=%d message=%d err=%s", textfmt.FormatPlainValue(event.RealmID), sentMsg.Chat.ID, sentMsg.MessageID, textfmt.FormatPlainError(err))
	}
	if res.Error == nil && res.RowsAffected == 0 {
		log.Printf("sect secret realm live board message id record missed: realm=%s chat=%d message=%d", textfmt.FormatPlainValue(event.RealmID), sentMsg.Chat.ID, sentMsg.MessageID)
	}
	return nil
}

func handleSectSecretRealmRank(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "排行", err)
		return
	}

	event, realmErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, time.Now())
	if realmErr != nil && !errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		log.Printf("⚠️ 宗门秘境排行活动读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(realmErr))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境排行暂时读取失败，请稍后重试。")
		return
	}
	if errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		telegram.ReplyText(bot, chatID, "📜 当前宗门暂无秘境记录。")
		return
	}

	participants, err := sectSecretRealmTopParticipants(event.RealmID, 10)
	if err != nil {
		log.Printf("⚠️ 宗门秘境排行读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境排行暂时读取失败，请稍后重试。")
		return
	}

	if len(participants) == 0 {
		telegram.ReplyText(bot, chatID, "📜 当前秘境暂无参与者。"+sectSecretRealmLiveRefreshNotice(event))
		return
	}

	var b strings.Builder
	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境排行配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 秘境配置快照读取失败，请联系管理员处理。")
		return
	}
	b.WriteString(fmt.Sprintf("🏆 <b>宗门秘境排行 · %s</b>\n档位：<code>%s</code>\n\n", html.EscapeString(event.Name), html.EscapeString(profile.Name)))

	for i, p := range participants {
		dropText := sectSecretRealmDropHTML(p.RewardDropItem, p.RewardDropQuantity)
		b.WriteString(fmt.Sprintf(
			"%d. %s %s 新增：<code>%.1f</code> 小时，积分 +<code>%d</code>，贡献 +<code>%d</code>，声望 +<code>%d</code>，掉落 %s\n",
			i+1,
			textfmt.TelegramNameHTML(p.UserID, p.UserName),
			sectSecretRealmRealmHTML(p.MajorRealm, p.MinorRealm),
			p.DeltaHours,
			p.RewardPoints,
			p.RewardContribution,
			p.RewardPrestige,
			dropText,
		))
	}

	b.WriteString(sectSecretRealmLiveRefreshNotice(event))
	telegram.ReplyHTML(bot, chatID, b.String())
}

func handleSectSecretRealmDetail(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, args []string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "明细", err)
		return
	}

	targetUserID := userID
	if len(args) > 0 {
		if !canOperateSectSecretRealm(member.Role) && !storage.IsSuperAdmin(userID) {
			telegram.ReplyText(bot, chatID, "❌ 只有宗主、长老或超级管理员可以查看他人秘境明细。")
			return
		}
		parsed, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
		if err != nil || parsed <= 0 {
			telegram.ReplyHTML(bot, chatID, "❌ 用法：<code>宗门秘境明细</code> 或 <code>宗门秘境明细 用户ID</code>")
			return
		}
		targetUserID = parsed
	}

	event, realmErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, time.Now())
	if realmErr != nil && !errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		log.Printf("⚠️ 宗门秘境明细活动读取失败: sect=%d user=%d target=%d err=%s", member.SectID, userID, targetUserID, textfmt.FormatPlainError(realmErr))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境明细暂时读取失败，请稍后重试。")
		return
	}
	if errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		telegram.ReplyText(bot, chatID, "📜 当前宗门暂无秘境记录。")
		return
	}

	var participant model.SectSecretRealmParticipant
	if err := storage.DB.Where("realm_id = ? AND user_id = ?", event.RealmID, targetUserID).First(&participant).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if status, found, statusErr := activityEntryStatus(activityEntryRealm, event.RealmID, targetUserID, msg.From); statusErr == nil && found {
				telegram.ReplyTextToMessage(bot, msg, status)
				return
			}
			telegram.ReplyText(bot, chatID, "📜 未找到该道友在本次秘境中的参与记录。")
		} else {
			log.Printf("⚠️ 宗门秘境明细参与记录读取失败: realm=%s user=%d target=%d err=%s", textfmt.FormatPlainValue(event.RealmID), userID, targetUserID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "📜 宗门秘境明细暂时读取失败，请稍后重试。")
		}
		return
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境明细配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 秘境配置快照读取失败，请联系管理员处理。")
		return
	}
	capText := "否"
	if participant.RawCapped {
		capText = "是"
	}
	dropText := sectSecretRealmDropHTML(participant.RewardDropItem, participant.RewardDropQuantity)
	baselineText := "旧记录未保存日基线"
	if participant.ListeningSnapshot.BaselineDay != "" {
		baselineText = fmt.Sprintf("%s，%.2f 小时", participant.ListeningSnapshot.BaselineDay, participant.ListeningSnapshot.BaselineSeconds/3600)
	}
	var name string
	if participant.UserID == userID {
		name = storage.GroupNameWithFallback(msg.From, participant.UserName)
	} else {
		name = storage.GroupNameIn(storage.DB, participant.UserID, participant.UserName)
	}
	telegram.ReplyHTML(bot, chatID, fmt.Sprintf(
		"📜 <b>宗门秘境明细 · %s</b>\n\n"+
			"道友：%s\n"+
			"境界：%s\n"+
			"档位：<code>%s</code>\n"+
			"状态：<code>%s</code>\n\n"+
			"有效听书基线：%s\n"+
			"观测增量：<code>%.2f</code> 小时\n"+
			"墙钟上限：<code>%.2f</code> 小时\n"+
			"是否封顶：<code>%s</code>\n"+
			"采用增量：<code>%.2f</code> 小时\n"+
			"秘境压制后：<code>%.2f</code> 小时\n"+
			"护道加成：<code>%d%%</code>\n"+
			"最终秘境净修为：<code>%.2f</code> 小时\n\n"+
			"积分 +<code>%d</code>，贡献 +<code>%d</code>，声望 +<code>%d</code>，掉落 %s%s",
		html.EscapeString(event.Name),
		textfmt.TelegramNameHTML(participant.UserID, name),
		sectSecretRealmRealmHTML(participant.MajorRealm, participant.MinorRealm),
		html.EscapeString(profile.Name),
		html.EscapeString(event.Status),
		html.EscapeString(baselineText),
		participant.ObservedRawDeltaSeconds/3600,
		participant.WallClockCapSeconds/3600,
		capText,
		participant.RawDeltaSeconds/3600,
		participant.SuppressedHours,
		participant.GuardianBonusPercent,
		participant.DeltaHours,
		participant.RewardPoints,
		participant.RewardContribution,
		participant.RewardPrestige,
		dropText,
		activityListeningSnapshotNotice(participant.ListeningSnapshot)+sectSecretRealmLiveRefreshNotice(event),
	))
}

// freshSectSecretRealmSnapshotFromLocalDailyStats 复用宗门任务路径的 10 分钟新鲜度口径
// （dailyListeningABSFetchMinInterval），用本地每日统计汇总出与 ABS 直读同语义的快照。
func freshSectSecretRealmSnapshotFromLocalDailyStats(absUserID string) (sectSecretRealmListeningSnapshot, bool) {
	if storage.DB == nil || strings.TrimSpace(absUserID) == "" {
		return sectSecretRealmListeningSnapshot{}, false
	}
	var u model.User
	if err := storage.DB.Select("telegram_id", "abs_user_id").Where("abs_user_id = ?", absUserID).First(&u).Error; err != nil {
		return sectSecretRealmListeningSnapshot{}, false
	}
	now := time.Now()
	var stats []model.DailyListeningStat
	if err := storage.DB.Where("user_id = ? AND abs_user_id = ? AND day_key IN ?", u.TelegramID, absUserID,
		[]string{SectDayKey(now), SectDayKey(now.In(storage.DailyOperationsLocation).AddDate(0, 0, -1))}).
		Find(&stats).Error; err != nil {
		return sectSecretRealmListeningSnapshot{}, false
	}
	fresh := false
	for _, stat := range stats {
		if listeningTimestampFresh(stat.LastFetchedAt, now, dailyListeningABSFetchMinInterval) {
			fresh = true
			break
		}
	}
	if !fresh {
		return sectSecretRealmListeningSnapshot{}, false
	}
	_, okHours := syncCultivationFromDailyListeningStatsAt(u.TelegramID, now)
	effectiveHours, totalOK := secretRealmCultivationTotal(u.TelegramID)
	if !okHours || !totalOK {
		return sectSecretRealmListeningSnapshot{}, false
	}
	daySeconds := 0.0
	for _, stat := range stats {
		if stat.DayKey == SectDayKey(now) {
			daySeconds = dailyListeningCreditSeconds(stat.DayKey, stat.CappedSeconds, now)
		}
	}
	return sectSecretRealmListeningSnapshot{
		EffectiveHours: effectiveHours,
		DayKey:         SectDayKey(now), DaySeconds: daySeconds, FetchedAt: now,
	}, true
}

func fetchSectSecretRealmListeningSnapshotFromABS(absUserID string) (sectSecretRealmListeningSnapshot, error) {
	// The statistics request and its validated write form one operation with
	// respect to full batches; never carry an old response across a batch wait.
	if !listeningRefreshMu.TryRLock() {
		return sectSecretRealmListeningSnapshot{}, ErrListeningNotFresh
	}
	defer listeningRefreshMu.RUnlock()
	sample, err := sampleListeningDay(listeningDaySampleRequest{
		AbsUserID: absUserID, NotBefore: time.Now(), Priority: listeningRequestEntry, QueueWait: listeningQueryWait,
	})
	if err != nil {
		return sectSecretRealmListeningSnapshot{}, err
	}
	day, seconds, fetchedAt, observedAt := sample.Day, sample.Seconds, sample.RequestedAt, sample.CompletedAt
	effectiveHours := 0.0
	if storage.DB != nil {
		var u model.User
		readErr := storage.DB.Select("telegram_id", "abs_user_id").Where("abs_user_id = ?", absUserID).First(&u).Error
		if readErr == nil {
			credited, err := recordCurrentListeningDay(u.TelegramID, absUserID, seconds, fetchedAt)
			if err == nil {
				// 秘境基线使用落库的累计净修为。
				// The official source write already settled all changed days atomically.
				syncedEffectiveHours, ok := secretRealmCultivationTotal(u.TelegramID)
				if !ok {
					return sectSecretRealmListeningSnapshot{}, storage.ErrDailyListeningStatsReadFailed
				}
				effectiveHours = syncedEffectiveHours
			} else {
				return sectSecretRealmListeningSnapshot{}, fmt.Errorf("record secret realm listening stats: %w", err)
			}
			return sectSecretRealmListeningSnapshot{
				EffectiveHours: effectiveHours,
				DayKey:         day, DaySeconds: credited[day], FetchedAt: observedAt,
			}, nil
		}
		return sectSecretRealmListeningSnapshot{}, fmt.Errorf("read secret realm user: %w", readErr)
	}

	if SectDayKey(observedAt) != day {
		return sectSecretRealmListeningSnapshot{}, ErrListeningNotFresh
	}
	credited := dailyListeningCreditSeconds(day, seconds, observedAt)
	return sectSecretRealmListeningSnapshot{
		EffectiveHours: calculateSectEffectiveHoursFromSeconds(credited),
		DayKey:         day, DaySeconds: credited, FetchedAt: observedAt,
	}, nil
}

// Secret-realm snapshots must reject broken retreat evidence, even though ordinary
// settlement deliberately freezes an affected component. Read the settled profile
// and validate evidence in one snapshot without reconstructing historical days.
func secretRealmCultivationTotal(userID int64) (float64, bool) {
	var total float64
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var profile model.Cultivation
		if err := tx.Where("user_id = ?", userID).First(&profile).Error; err != nil {
			return err
		}
		var retreats []model.SectCaveRetreat
		if err := tx.Select("listening_evidence_json").Where("user_id = ? AND start_at <= ?", userID, time.Now()).Find(&retreats).Error; err != nil {
			return err
		}
		for _, retreat := range retreats {
			if err := validateSectRetreatListening(retreat); err != nil {
				return err
			}
		}
		total = profile.TotalAudioTime
		return nil
	})
	return total, err == nil
}
