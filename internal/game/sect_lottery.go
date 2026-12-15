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

	"ccoff-abs-bot/internal/background"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	sectLotteryModeCount = "count"
	sectLotteryModeTime  = "time"

	sectLotteryStatusActive    = "active"
	sectLotteryStatusDrawing   = "drawing"
	sectLotteryStatusDrawn     = "drawn"
	sectLotteryStatusCancelled = "cancelled"

	sectLotteryPrizePending   = "pending"
	sectLotteryPrizeAssigned  = "assigned"
	sectLotteryPrizeDelivered = "delivered"
	sectLotteryPrizeFailed    = "failed"

	sectLotteryWinnerAssigned  = "assigned"
	sectLotteryWinnerDelivered = "delivered"
	sectLotteryWinnerFailed    = "failed"

	sectLotteryReminderDelivered = "delivered"
	sectLotteryReminderFailed    = "failed"

	sectLotteryTitleMinRunes        = 2
	sectLotteryTitleMaxRunes        = 60
	sectLotterySecretMaxLen         = 200
	sectLotteryMaxSecrets           = 100
	sectLotteryMinContribution      = 100
	sectLotterySchedulerInterval    = time.Minute
	sectLotteryMaxScheduledDraws    = 20
	sectLotteryCreateConfirmCommand = "确认创建宗门抽奖"
)

func upsertSectLotteryReminderRecord(db *gorm.DB, reminder *model.SectLotteryReminder) error {
	if db == nil || reminder == nil {
		return fmt.Errorf("SECT_LOTTERY_REMINDER_INVALID")
	}
	entry := *reminder
	entry.UserName = textfmt.FormatPlainValue(entry.UserName)
	entry.Status = textfmt.FormatPlainValue(entry.Status)
	entry.LastError = textfmt.FormatPlainValue(entry.LastError)
	res := db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "lottery_id"}, {Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"sect_id":    entry.SectID,
			"user_name":  entry.UserName,
			"status":     entry.Status,
			"last_error": entry.LastError,
			"sent_at":    entry.SentAt,
			"updated_at": entry.UpdatedAt,
		}),
	}).Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_LOTTERY_REMINDER_UPSERT_MISSED")
	}
	*reminder = entry
	return nil
}

func createSectLotteryInTx(tx *gorm.DB, lot *model.SectLottery) error {
	if tx == nil || lot == nil {
		return fmt.Errorf("SECT_LOTTERY_INVALID")
	}
	lot.SectName = textfmt.FormatPlainValue(lot.SectName)
	lot.CreatorName = textfmt.FormatPlainValue(lot.CreatorName)
	lot.Title = textfmt.FormatPlainValue(lot.Title)
	lot.Status = textfmt.FormatPlainValue(lot.Status)
	lot.Mode = textfmt.FormatPlainValue(lot.Mode)
	res := tx.Create(lot)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_LOTTERY_CREATE_MISSED")
	}
	return nil
}

func createSectLotteryPrizeInTx(tx *gorm.DB, prize *model.SectLotteryPrize) error {
	if tx == nil || prize == nil {
		return fmt.Errorf("SECT_LOTTERY_PRIZE_INVALID")
	}
	prize.Preview = textfmt.FormatPlainValue(prize.Preview)
	prize.Status = textfmt.FormatPlainValue(prize.Status)
	res := tx.Create(prize)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_LOTTERY_PRIZE_CREATE_MISSED")
	}
	return nil
}

func createSectLotteryEntryInTx(tx *gorm.DB, entry *model.SectLotteryEntry) error {
	if tx == nil || entry == nil {
		return fmt.Errorf("SECT_LOTTERY_ENTRY_INVALID")
	}
	entry.UserName = textfmt.FormatPlainValue(entry.UserName)
	res := tx.Create(entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrLotteryAlreadyJoined
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_LOTTERY_ENTRY_CREATE_MISSED")
	}
	return nil
}

func createSectLotteryWinnerInTx(tx *gorm.DB, winner *model.SectLotteryWinner) (bool, error) {
	if tx == nil || winner == nil {
		return false, fmt.Errorf("SECT_LOTTERY_WINNER_INVALID")
	}
	winner.UserName = textfmt.FormatPlainValue(winner.UserName)
	winner.Status = textfmt.FormatPlainValue(winner.Status)
	res := tx.Create(winner)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return false, nil
		}
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, fmt.Errorf("SECT_LOTTERY_WINNER_CREATE_MISSED")
	}
	return true, nil
}

func HandleSectLotteryCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil {
		return false
	}
	text = strings.TrimSpace(text)
	if session == nil {
		session = telegram.GetSession(msg.From.ID)
	}

	if msg.Chat.IsPrivate() && strings.HasPrefix(session.GetStep(), "WAITING_SECT_LOTTERY_") {
		handleSectLotteryCreateStep(bot, msg, text, session)
		return true
	}
	switch text {
	case "参加宗门抽奖", "查看宗门抽奖", "重发宗门抽奖", "提醒宗门抽奖", "补发宗门抽奖提醒", "取消宗门抽奖":
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		if !msg.Chat.IsPrivate() {
			telegram.SendPlainText(bot, msg.Chat.ID, "宗门抽奖操作请私聊 Bot 执行。")
		} else {
			telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable(text+" 活动ID"))
		}
		return true
	}

	switch {
	case text == "创建宗门抽奖":
		startSectLotteryCreateWizard(bot, msg, session)
		return true
	case text == "宗门抽奖":
		showSectLotteryList(bot, msg)
		return true
	case strings.HasPrefix(text, "参加宗门抽奖 "):
		handleJoinSectLotteryCommand(bot, msg, strings.TrimSpace(strings.TrimPrefix(text, "参加宗门抽奖 ")))
		return true
	case strings.HasPrefix(text, "查看宗门抽奖 "):
		handleSectLotteryDetailCommand(bot, msg, strings.TrimSpace(strings.TrimPrefix(text, "查看宗门抽奖 ")))
		return true
	case strings.HasPrefix(text, "重发宗门抽奖 "):
		handleRetrySectLotteryDeliveryCommand(bot, msg, strings.TrimSpace(strings.TrimPrefix(text, "重发宗门抽奖 ")))
		return true
	case strings.HasPrefix(text, "提醒宗门抽奖 "):
		handleRemindSectLotteryMembersCommand(bot, msg, strings.TrimSpace(strings.TrimPrefix(text, "提醒宗门抽奖 ")))
		return true
	case strings.HasPrefix(text, "补发宗门抽奖提醒 "):
		handleRemindSectLotteryMembersCommand(bot, msg, strings.TrimSpace(strings.TrimPrefix(text, "补发宗门抽奖提醒 ")))
		return true
	case strings.HasPrefix(text, "取消宗门抽奖 "):
		handleCancelSectLotteryCommand(bot, msg, strings.TrimSpace(strings.TrimPrefix(text, "取消宗门抽奖 ")))
		return true
	default:
		return false
	}
}

func startSectLotteryCreateWizard(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) {
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "宗门抽奖创建请私聊 Bot 执行。")
		return
	}
	member, sect, err := sectLotteryCreatorContext(msg.From.ID)
	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, sectLotteryActionErrorText(err))
		return
	}
	if !canUpgradeSectAsset(member.Role) {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 只有宗主或长老可以创建宗门抽奖。")
		return
	}

	telegram.ClearSession(msg.From.ID)
	session = telegram.GetSession(msg.From.ID)
	session.SetTemp("sect_lottery_sect_id", strconv.FormatInt(int64(sect.ID), 10))
	session.SetTemp("sect_lottery_sect_name", sect.Name)
	session.SetStep("WAITING_SECT_LOTTERY_TITLE")
	telegram.UserSessions.Store(msg.From.ID, session)
	telegram.SendPlainText(bot, msg.Chat.ID, "🎁 创建宗门抽奖\n\n第一步：请输入活动标题，2-60 个字，不能包含换行、制表符或控制字符。\n发送“"+textfmt.Copyable("取消")+"”可退出。")
}

func handleSectLotteryCreateStep(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState) {
	userID := msg.From.ID
	chatID := msg.Chat.ID
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, chatID, "宗门抽奖创建请私聊 Bot 执行。")
		return
	}
	if text == "取消" {
		telegram.ClearSession(userID)
		telegram.SendPlainText(bot, chatID, "已取消宗门抽奖创建。")
		return
	}

	switch session.GetStep() {
	case "WAITING_SECT_LOTTERY_TITLE":
		title, ok := normalizeSectLotteryTitle(text)
		if !ok {
			telegram.SendPlainText(bot, chatID, "活动标题需为 2-60 个字，且不能包含换行、制表符或控制字符，请重新发送：")
			return
		}
		session.SetTemp("sect_lottery_title", title)
		session.SetStep("WAITING_SECT_LOTTERY_MODE")
		telegram.UserSessions.Store(userID, session)
		telegram.SendPlainText(bot, chatID, "第二步：请选择开奖模式。\n\n发送："+textfmt.Copyable("人数")+"\n或发送："+textfmt.Copyable("时间"))
	case "WAITING_SECT_LOTTERY_MODE":
		switch text {
		case "人数":
			session.SetTemp("sect_lottery_mode", sectLotteryModeCount)
			session.SetStep("WAITING_SECT_LOTTERY_LIMIT")
			telegram.UserSessions.Store(userID, session)
			telegram.SendPlainText(bot, chatID, "第三步：请输入满多少人开奖，范围 1-100000：")
		case "时间":
			session.SetTemp("sect_lottery_mode", sectLotteryModeTime)
			session.SetStep("WAITING_SECT_LOTTERY_DRAW_TIME")
			telegram.UserSessions.Store(userID, session)
			telegram.SendPlainText(bot, chatID, "第三步：请输入开奖时间。\n\n支持两种格式：\n"+"1. 分钟数"+"，例如："+textfmt.Copyable("60")+"\n2. 固定时间，例如："+textfmt.Copyable("2026-06-07 20:00:00"))
		default:
			telegram.SendPlainText(bot, chatID, "模式不识别，请发送“"+textfmt.Copyable("人数")+"”或“"+textfmt.Copyable("时间")+"”。")
		}
	case "WAITING_SECT_LOTTERY_LIMIT":
		limit, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil || limit < 1 || limit > 100000 {
			telegram.SendPlainText(bot, chatID, "人数限制需为 1-100000 的整数，请重新输入：")
			return
		}
		session.SetTemp("sect_lottery_limit", strconv.Itoa(limit))
		session.SetStep("WAITING_SECT_LOTTERY_SECRETS")
		telegram.UserSessions.Store(userID, session)
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("第四步：请逐行发送卡密，最多 %d 条，单条最多 %d 字。\n\n重复卡密会拒绝创建，空行会忽略。", sectLotteryMaxSecrets, sectLotterySecretMaxLen))
	case "WAITING_SECT_LOTTERY_DRAW_TIME":
		drawAt, drawDesc, err := textfmt.ParseLotteryDrawTimeInput(text, time.Now())
		if err != nil {
			telegram.SendPlainText(bot, chatID, textfmt.FormatPlainError(err))
			return
		}
		session.SetTemp("sect_lottery_draw_at", strconv.FormatInt(drawAt.Unix(), 10))
		session.SetTemp("sect_lottery_draw_desc", drawDesc)
		session.SetStep("WAITING_SECT_LOTTERY_SECRETS")
		telegram.UserSessions.Store(userID, session)
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("第四步：请逐行发送卡密，最多 %d 条，单条最多 %d 字。\n\n重复卡密会拒绝创建，空行会忽略。", sectLotteryMaxSecrets, sectLotterySecretMaxLen))
	case "WAITING_SECT_LOTTERY_SECRETS":
		secrets, err := parseSectLotterySecrets(text)
		if err != nil {
			telegram.SendPlainText(bot, chatID, "卡密格式有误："+textfmt.FormatPlainError(err)+"\n\n请重新逐行发送卡密。")
			return
		}
		session.SetTemp("sect_lottery_secrets", strings.Join(secrets, "\n"))
		session.SetStep("WAITING_SECT_LOTTERY_CONFIRM")
		telegram.UserSessions.Store(userID, session)
		telegram.SendPlainText(bot, chatID, formatSectLotteryCreateConfirm(session, len(secrets)))
	case "WAITING_SECT_LOTTERY_CONFIRM":
		if text != sectLotteryCreateConfirmCommand {
			telegram.ClearSession(userID)
			telegram.SendPlainText(bot, chatID, "已取消宗门抽奖创建。")
			return
		}
		lotteryID, err := createSectLotteryFromSession(msg, session)
		if err != nil {
			telegram.SendPlainText(bot, chatID, "❌ 创建宗门抽奖失败："+textfmt.FormatPlainError(err))
			return
		}
		telegram.ClearSession(userID)
		result := background.Submit(fmt.Sprintf("sect_lottery_delivery:%d", lotteryID), func() {
			success, failed := remindSectLotteryMembers(bot, lotteryID)
			telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 宗门抽奖 #%d 成员提醒发送完成：成功 %d，失败 %d", lotteryID, success, failed))
		})
		notice := "成员提醒已提交后台发送。"
		if result == background.Full {
			notice = fmt.Sprintf("后台繁忙，请稍后发送「提醒宗门抽奖 %d」补发成员提醒。", lotteryID)
		}
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 宗门抽奖已创建\n\n活动ID：%d\n\n成员私聊发送：\n"+textfmt.Copyable("参加宗门抽奖 %d")+"\n\n%s", lotteryID, lotteryID, notice))
	default:
		telegram.ClearSession(userID)
		telegram.SendPlainText(bot, chatID, "宗门抽奖创建会话异常，已中止。")
	}
}

func parseSectLotterySessionInt(session *telegram.SessionState, key string, minValue, maxValue int) (int, error) {
	raw := strings.TrimSpace(session.GetTemp(key))
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid sect lottery session integer: key=%s value=%s err=%w", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw), err)
	}
	if value < minValue || value > maxValue {
		return 0, fmt.Errorf("sect lottery session integer out of range: key=%s value=%d range=%d-%d", textfmt.FormatPlainValue(key), value, minValue, maxValue)
	}
	return value, nil
}

func parseSectLotterySessionInt64(session *telegram.SessionState, key string) (int64, error) {
	raw := strings.TrimSpace(session.GetTemp(key))
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid sect lottery session integer: key=%s value=%s err=%w", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw), err)
	}
	if value <= 0 {
		return 0, fmt.Errorf("sect lottery session integer out of range: key=%s value=%d", textfmt.FormatPlainValue(key), value)
	}
	return value, nil
}

func parseSectLotterySessionUnixTime(session *telegram.SessionState, key string, now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(session.GetTemp(key))
	unixValue, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid sect lottery session time: key=%s value=%s err=%w", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw), err)
	}
	drawAt := time.Unix(unixValue, 0)
	if !drawAt.After(now) {
		return time.Time{}, fmt.Errorf("sect lottery session time is not in future: key=%s value=%s", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw))
	}
	return drawAt, nil
}

func createSectLotteryFromSession(msg *tgbotapi.Message, session *telegram.SessionState) (uint, error) {
	if msg == nil || msg.From == nil {
		return 0, storage.ErrTelegramUserMissing
	}
	member, sect, err := sectLotteryCreatorContext(msg.From.ID)
	if err != nil {
		return 0, err
	}
	if !canUpgradeSectAsset(member.Role) {
		return 0, storage.ErrSectNoPermission
	}
	sectID, err := parseSectLotterySessionInt64(session, "sect_lottery_sect_id")
	if err != nil {
		return 0, err
	}
	if sectID != int64(sect.ID) {
		return 0, storage.ErrSectNotFound
	}
	title, ok := normalizeSectLotteryTitle(session.GetTemp("sect_lottery_title"))
	if !ok {
		return 0, fmt.Errorf("INVALID_TITLE")
	}
	mode := session.GetTemp("sect_lottery_mode")
	secrets, err := parseSectLotterySecrets(session.GetTemp("sect_lottery_secrets"))
	if err != nil {
		return 0, err
	}

	lot := model.SectLottery{
		SectID:      int64(sect.ID),
		SectName:    sect.Name,
		CreatorID:   msg.From.ID,
		CreatorName: textfmt.GetTelegramDisplayName(msg.From),
		Title:       title,
		Status:      sectLotteryStatusActive,
		Mode:        mode,
		PrizeCount:  len(secrets),
	}
	if mode == sectLotteryModeCount {
		limit, err := parseSectLotterySessionInt(session, "sect_lottery_limit", 1, 100000)
		if err != nil {
			return 0, err
		}
		lot.TargetEntryCount = limit
	} else if mode == sectLotteryModeTime {
		drawAt, err := parseSectLotterySessionUnixTime(session, "sect_lottery_draw_at", time.Now())
		if err != nil {
			return 0, err
		}
		lot.DrawAt = &drawAt
	} else {
		return 0, fmt.Errorf("INVALID_MODE")
	}

	var lotteryID uint
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := createSectLotteryInTx(tx, &lot); err != nil {
			return err
		}
		for _, secret := range secrets {
			enc, err := encryptSectLotterySecret(secret)
			if err != nil {
				return err
			}
			if err := createSectLotteryPrizeInTx(tx, &model.SectLotteryPrize{
				LotteryID: lot.ID,
				CodeEnc:   enc,
				Preview:   security.MaskSecret(secret),
				Status:    sectLotteryPrizePending,
			}); err != nil {
				return err
			}
		}
		return storage.WriteAuditLogInTx(tx, msg.From.ID, "CREATE_SECT_LOTTERY", fmt.Sprintf("%d", lot.ID), 0,
			fmt.Sprintf("创建宗门抽奖 sect=%d title=%s mode=%s prizes=%d", sect.ID, textfmt.FormatPlainValue(title), textfmt.FormatPlainValue(mode), len(secrets)))
	})
	if err != nil {
		return 0, err
	}
	lotteryID = lot.ID
	return lotteryID, nil
}

func handleJoinSectLotteryCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawID string) {
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "宗门抽奖参与请私聊 Bot 执行。")
		return
	}
	id, err := strconv.ParseUint(strings.TrimSpace(rawID), 10, 64)
	if err != nil || id == 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("参加宗门抽奖 活动ID"))
		return
	}
	joined, target, shouldDraw, err := joinSectLottery(uint(id), msg.From)
	if err != nil {
		if errors.Is(err, storage.ErrLotteryAlreadyJoined) {
			if member, _, cErr := sectLotteryCreatorContext(msg.From.ID); cErr == nil && canUpgradeSectAsset(member.Role) {
				telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 你当前已经参与过本次宗门抽奖，请发送「查看宗门抽奖 %d」查看详情。", id))
				return
			}
		}
		telegram.SendPlainText(bot, msg.Chat.ID, sectLotteryActionErrorText(err))
		return
	}
	if target > 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 已参与宗门福利抽奖 #%d\n当前参与："+"%d/%d", id, joined, target))
	} else {
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 已参与宗门福利抽奖 #%d\n当前参与：%d", id, joined))
	}
	if shouldDraw {
		// The persisted active round and participant count let the scheduler
		// retry this draw if the bounded queue is full or the process restarts.
		background.Submit(fmt.Sprintf("sect_lottery_draw:%d", id), func() {
			if err := drawSectLottery(bot, uint(id), "participant_limit"); err != nil && !errors.Is(err, storage.ErrLotteryNotActive) {
				log.Printf("满人宗门抽奖后台开奖失败，将由巡检重试: lottery=%d err=%s", id, textfmt.FormatPlainError(err))
			}
		})
	}
}

func joinSectLottery(lotteryID uint, tgUser *tgbotapi.User) (int, int, bool, error) {
	if tgUser == nil {
		return 0, 0, false, storage.ErrTelegramUserMissing
	}
	joined := 0
	target := 0
	shouldDraw := false
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		txJoined := 0
		txTarget := 0
		txShouldDraw := false
		var lot model.SectLottery
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND status = ?", lotteryID, sectLotteryStatusActive).First(&lot).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			return storage.ErrLotteryNotActive
		}
		if lot.Mode == sectLotteryModeTime && lot.DrawAt != nil && !time.Now().Before(*lot.DrawAt) {
			return storage.ErrLotteryWaitingDraw
		}

		var member model.SectMember
		if err := tx.Where("sect_id = ? AND user_id = ?", lot.SectID, tgUser.ID).First(&member).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			return storage.ErrNotInSect
		}
		if err := validateSectLotteryUserEligibleTx(tx, member); err != nil {
			return err
		}
		totalContribution, err := sectShopMemberTotalContributionTx(tx, member)
		if err != nil {
			return err
		}
		if totalContribution < sectLotteryMinContribution {
			return storage.ErrSectLotteryContributionTooLow
		}

		entry := model.SectLotteryEntry{
			LotteryID:              lotteryID,
			SectID:                 lot.SectID,
			UserID:                 tgUser.ID,
			UserName:               textfmt.GetTelegramDisplayName(tgUser),
			HistoricalContribution: totalContribution,
			JoinedAt:               time.Now(),
		}
		if err := createSectLotteryEntryInTx(tx, &entry); err != nil {
			return err
		}

		var count int64
		if err := tx.Model(&model.SectLotteryEntry{}).Where("lottery_id = ?", lotteryID).Count(&count).Error; err != nil {
			return err
		}
		txJoined = int(count)
		txTarget = lot.TargetEntryCount
		entryRes := tx.Model(&model.SectLottery{}).
			Where("id = ? AND status = ?", lotteryID, sectLotteryStatusActive).
			Update("entry_count", txJoined)
		if entryRes.Error != nil {
			return entryRes.Error
		}
		if entryRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_LOTTERY_ENTRY_COUNT_STATE_CHANGED")
		}
		txShouldDraw = lot.Mode == sectLotteryModeCount && lot.TargetEntryCount > 0 && txJoined >= lot.TargetEntryCount
		joined = txJoined
		target = txTarget
		shouldDraw = txShouldDraw
		return nil
	})
	if err != nil {
		return 0, 0, false, err
	}
	return joined, target, shouldDraw, nil
}
