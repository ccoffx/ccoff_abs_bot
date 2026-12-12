package game

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func createSectHornBroadcastInTx(tx *gorm.DB, broadcast *model.SectHornBroadcast) error {
	if tx == nil || broadcast == nil {
		return fmt.Errorf("SECT_HORN_BROADCAST_INVALID")
	}
	broadcast.HornID = textfmt.FormatPlainValue(broadcast.HornID)
	broadcast.Scope = textfmt.FormatPlainValue(broadcast.Scope)
	broadcast.SectName = textfmt.FormatPlainValue(broadcast.SectName)
	broadcast.SenderName = textfmt.FormatPlainValue(broadcast.SenderName)
	broadcast.SenderRole = textfmt.FormatPlainValue(broadcast.SenderRole)
	broadcast.Status = textfmt.FormatPlainValue(broadcast.Status)
	broadcast.LastError = textfmt.FormatPlainValue(broadcast.LastError)
	res := tx.Create(broadcast)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_HORN_BROADCAST_CREATE_MISSED")
	}
	return nil
}

func createSectHornDeliveriesInTx(tx *gorm.DB, deliveries []model.SectHornDelivery) error {
	if tx == nil || len(deliveries) == 0 {
		return fmt.Errorf("SECT_HORN_DELIVERIES_INVALID")
	}
	for i := range deliveries {
		deliveries[i].HornID = textfmt.FormatPlainValue(deliveries[i].HornID)
		deliveries[i].UserName = textfmt.FormatPlainValue(deliveries[i].UserName)
		deliveries[i].Status = textfmt.FormatPlainValue(deliveries[i].Status)
		deliveries[i].Error = textfmt.FormatPlainValue(deliveries[i].Error)
	}
	res := tx.CreateInBatches(&deliveries, 500)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != int64(len(deliveries)) {
		return fmt.Errorf("SECT_HORN_DELIVERIES_CREATE_MISSED")
	}
	return nil
}

type sectHornRecipient struct {
	UserID      int64
	UserName    string
	DisplayName string
	Nickname    string
}

type sectHornPreview struct {
	Scope          string
	SectID         int64
	SectName       string
	SenderRole     string
	Cost           int
	RecipientCount int
	Content        string
}

type sectHornCreateResult struct {
	HornID         string
	Scope          string
	SectID         int64
	SectName       string
	Cost           int
	RecipientCount int
}

type sectHornCooldownError struct {
	Until time.Time
	Text  string
}

func (e *sectHornCooldownError) Error() string {
	return "SECT_HORN_COOLDOWN"
}

const (
	sectHornScopeSect  = "sect"
	sectHornScopeWorld = "world"

	sectHornCost  = 2
	worldHornCost = 5

	sectHornContentMinRunes = 5
	sectHornContentMaxRunes = 200

	sectHornSectCooldown        = 5 * time.Minute
	sectHornWorldSectCooldown   = time.Hour
	sectHornWorldGlobalCooldown = 5 * time.Minute

	sectHornStatusQueued    = "queued"
	sectHornStatusSending   = "sending"
	sectHornStatusCompleted = "completed"

	sectHornDeliveryPending   = "pending"
	sectHornDeliverySending   = "sending"
	sectHornDeliverySent      = "sent"
	sectHornDeliveryFailed    = "failed"
	sectHornDeliveryUncertain = "uncertain"

	sectHornDispatchInterval = 100 * time.Millisecond
	sectHornStaleSendingAge  = 10 * time.Minute
)

var (
	sectHornCreateMutex   sync.Mutex
	sectHornDispatchMutex sync.Mutex
	sectHornLinkPattern   = regexp.MustCompile(`(?i)(https?://|www\.|t\.me/|telegram\.me/)`)
)

func sectHornPointDescriptionSectName(name string) string {
	return textfmt.LotteryDisplayText(name, 80, "-")
}

func handleSectHornStart(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, scope string, rawContent string) {
	if msg == nil || msg.Chat == nil || msg.From == nil {
		return
	}

	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "📣 喇叭需要私聊我发送，避免正文提前公开。\n\n用法："+textfmt.Copyable("宗门喇叭 内容")+"\n或：世界喇叭 内容")
		return
	}

	if strings.TrimSpace(rawContent) == "" {
		telegram.SendPlainText(bot, msg.Chat.ID, sectHornUsageText(scope))
		return
	}

	content, err := validateSectHornContent(rawContent)
	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, sectHornUsageText(scope)+"\n\n"+sectHornValidationMessage(err))
		return
	}

	preview, err := buildSectHornPreview(msg.From.ID, scope, content, time.Now())
	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, sectHornActionErrorText(err))
		return
	}

	session := telegram.GetSession(msg.From.ID)
	session.SetTemp("sect_horn_scope", preview.Scope)
	session.SetTemp("sect_horn_content", preview.Content)
	session.SetStep("WAITING_CONFIRM_SECT_HORN")
	telegram.UserSessions.Store(msg.From.ID, session)

	telegram.SendPlainText(bot, msg.Chat.ID, formatSectHornPreview(preview))
}

func HandleSectHornSession(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState, text string) {
	if msg == nil || msg.Chat == nil || msg.From == nil || session == nil {
		return
	}

	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "📣 喇叭确认请在私聊中完成。")
		return
	}

	scope := session.GetTemp("sect_horn_scope")
	content := session.GetTemp("sect_horn_content")
	wantConfirm := sectHornConfirmText(scope)
	if text != wantConfirm {
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("请回复："+textfmt.Copyable("%s")+"\n发送“"+textfmt.Copyable("取消")+"”可退出。", wantConfirm))
		return
	}

	sectHornCreateMutex.Lock()
	result, err := createSectHornBroadcast(msg.From, scope, content)
	sectHornCreateMutex.Unlock()

	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, sectHornActionErrorText(err))
		telegram.ClearSession(msg.From.ID)
		return
	}

	telegram.ClearSession(msg.From.ID)
	telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf(
		"✅ %s已提交。\n\n扣除积分：%d\n接收人数：%d\n系统会逐位道友私聊送达，完成后回报送达结果。",
		sectHornTitle(result.Scope),
		result.Cost,
		result.RecipientCount,
	))

	go deliverSectHornBroadcast(bot, result.HornID)
}

func StartSectHornDispatcher(bot *tgbotapi.BotAPI) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("⚠️ 宗门喇叭投递调度器 panic，已恢复: panic=%s", textfmt.FormatPlainValue(r))
			}
		}()

		time.Sleep(5 * time.Second)
		dispatchPendingSectHorns(bot)

		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			dispatchPendingSectHorns(bot)
		}
	}()
}

func dispatchPendingSectHorns(bot *tgbotapi.BotAPI) {
	if storage.DB == nil || bot == nil {
		return
	}

	staleBefore := time.Now().Add(-sectHornStaleSendingAge)
	var broadcasts []model.SectHornBroadcast
	if err := storage.DB.
		Where("status = ? OR (status = ? AND updated_at < ?)", sectHornStatusQueued, sectHornStatusSending, staleBefore).
		Order("created_at ASC").
		Limit(5).
		Find(&broadcasts).Error; err != nil {
		log.Printf("⚠️ 查询待投递喇叭失败: err=%s", textfmt.FormatPlainError(err))
		return
	}

	for _, broadcast := range broadcasts {
		deliverSectHornBroadcast(bot, broadcast.HornID)
	}
}

func deliverSectHornBroadcast(bot *tgbotapi.BotAPI, hornID string) {
	if storage.DB == nil || bot == nil || strings.TrimSpace(hornID) == "" {
		return
	}

	sectHornDispatchMutex.Lock()
	defer sectHornDispatchMutex.Unlock()

	staleBefore := time.Now().Add(-sectHornStaleSendingAge)
	res := storage.DB.Model(&model.SectHornBroadcast{}).
		Where(
			"horn_id = ? AND (status = ? OR (status = ? AND updated_at < ?))",
			hornID,
			sectHornStatusQueued,
			sectHornStatusSending,
			staleBefore,
		).
		Update("status", sectHornStatusSending)
	if res.Error != nil {
		log.Printf("⚠️ 喇叭投递状态占用失败: horn=%s err=%s", textfmt.FormatPlainValue(hornID), textfmt.FormatPlainError(res.Error))
		return
	}
	if res.RowsAffected == 0 {
		return
	}
	// A previous interrupted attempt may already be visible to its recipient.
	// Recover that result separately from messages that have never been sent.
	if err := storage.DB.Model(&model.SectHornDelivery{}).
		Where("horn_id = ? AND status = ?", hornID, sectHornDeliverySending).
		Updates(map[string]any{"status": sectHornDeliveryUncertain, "error": "投递中断，送达结果未确认，不自动重复发送"}).Error; err != nil {
		log.Printf("⚠️ 恢复喇叭投递状态失败: horn=%s err=%s", textfmt.FormatPlainValue(hornID), textfmt.FormatPlainError(err))
		return
	}

	var broadcast model.SectHornBroadcast
	if err := storage.DB.Where("horn_id = ?", hornID).First(&broadcast).Error; err != nil {
		log.Printf("⚠️ 读取喇叭广播失败: horn=%s err=%s", textfmt.FormatPlainValue(hornID), textfmt.FormatPlainError(err))
		return
	}

	var deliveries []model.SectHornDelivery
	if err := storage.DB.
		Where("horn_id = ? AND status = ?", hornID, sectHornDeliveryPending).
		Order("id ASC").
		Find(&deliveries).Error; err != nil {
		log.Printf("⚠️ 读取喇叭投递明细失败: horn=%s err=%s", textfmt.FormatPlainValue(hornID), textfmt.FormatPlainError(err))
		return
	}

	messageText := formatSectHornDeliveryMessage(broadcast)
	for _, delivery := range deliveries {
		claim := storage.DB.Model(&model.SectHornDelivery{}).
			Where("id = ? AND status = ?", delivery.ID, sectHornDeliveryPending).
			Update("status", sectHornDeliverySending)
		if claim.Error != nil {
			log.Printf("⚠️ 喇叭投递抢占失败: horn=%s user=%d err=%s", textfmt.FormatPlainValue(hornID), delivery.UserID, textfmt.FormatPlainError(claim.Error))
			return
		}
		if claim.RowsAffected != 1 {
			continue
		}
		now := time.Now()
		msg := tgbotapi.NewMessage(delivery.UserID, messageText)
		if _, err := telegram.SendNoAutoDelete(bot, msg); err != nil {
			errText := textfmt.TruncateRunes(textfmt.FormatTelegramSendError(err), 240)
			status := sectHornDeliveryUncertain
			if telegram.IsDefiniteTelegramSendFailure(err) {
				status = sectHornDeliveryFailed
			}
			updateRes := storage.DB.Model(&model.SectHornDelivery{}).
				Where("id = ? AND status = ?", delivery.ID, sectHornDeliverySending).
				Updates(map[string]interface{}{
					"status": status,
					"error":  errText,
				})
			if updateRes.Error == nil && updateRes.RowsAffected == 0 {
				log.Printf("SECT_HORN_DELIVERY_FAILED_STATE_CHANGED horn=%s user=%d", textfmt.FormatPlainValue(hornID), delivery.UserID)
			}
			if updateRes.Error != nil {
				updateErr := updateRes.Error
				log.Printf("⚠️ 记录喇叭投递失败状态异常: horn=%s user=%d err=%s", textfmt.FormatPlainValue(hornID), delivery.UserID, textfmt.FormatPlainError(updateErr))
			}
			log.Printf("⚠️ 喇叭私聊投递失败: horn=%s user=%d err=%s", textfmt.FormatPlainValue(hornID), delivery.UserID, errText)
		} else {
			updateRes := storage.DB.Model(&model.SectHornDelivery{}).
				Where("id = ? AND status = ?", delivery.ID, sectHornDeliverySending).
				Updates(map[string]interface{}{
					"status":  sectHornDeliverySent,
					"sent_at": &now,
					"error":   "",
				})
			if updateRes.Error == nil && updateRes.RowsAffected == 0 {
				log.Printf("SECT_HORN_DELIVERY_SENT_STATE_CHANGED horn=%s user=%d", textfmt.FormatPlainValue(hornID), delivery.UserID)
			}
			if updateRes.Error != nil {
				updateErr := updateRes.Error
				log.Printf("⚠️ 记录喇叭投递成功状态异常: horn=%s user=%d err=%s", textfmt.FormatPlainValue(hornID), delivery.UserID, textfmt.FormatPlainError(updateErr))
			}
		}
		time.Sleep(sectHornDispatchInterval)
	}

	completeSectHornBroadcast(bot, hornID)
}

func finalizeSectHornBroadcast(hornID string, now time.Time) (model.SectHornBroadcast, bool, error) {
	var broadcast model.SectHornBroadcast
	completed := false
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE sect_horn_broadcasts SET id = id WHERE horn_id = ?", hornID).Error; err != nil {
			return err
		}
		if err := tx.Where("horn_id = ?", hornID).First(&broadcast).Error; err != nil {
			return err
		}
		if broadcast.Status != sectHornStatusSending {
			return nil
		}
		var counts []struct {
			Status string
			Count  int
		}
		if err := tx.Model(&model.SectHornDelivery{}).Select("status, COUNT(*) AS count").
			Where("horn_id = ?", hornID).Group("status").Scan(&counts).Error; err != nil {
			return err
		}
		sent, failed, uncertain := 0, 0, 0
		for _, row := range counts {
			switch row.Status {
			case sectHornDeliveryPending, sectHornDeliverySending:
				return nil
			case sectHornDeliverySent:
				sent += row.Count
			case sectHornDeliveryFailed:
				failed += row.Count
			case sectHornDeliveryUncertain:
				uncertain += row.Count
			default:
				return fmt.Errorf("unknown horn delivery status %q", row.Status)
			}
		}
		if sent+failed+uncertain != broadcast.RecipientCount {
			return fmt.Errorf("horn recipient count mismatch: expected=%d actual=%d", broadcast.RecipientCount, sent+failed+uncertain)
		}
		res := tx.Model(&broadcast).Where("status = ?", sectHornStatusSending).
			Updates(map[string]any{
				"status": sectHornStatusCompleted, "success_count": sent,
				"failed_count": failed, "uncertain_count": uncertain,
				"completed_at": now, "last_error": "",
			})
		if res.Error != nil {
			return res.Error
		}
		completed = res.RowsAffected == 1
		return nil
	})
	return broadcast, completed && err == nil, err
}

func completeSectHornBroadcast(bot *tgbotapi.BotAPI, hornID string) {
	broadcast, completed, err := finalizeSectHornBroadcast(hornID, time.Now())
	if err != nil {
		log.Printf("⚠️ 喇叭完成状态写入失败: horn=%s err=%s", textfmt.FormatPlainValue(hornID), textfmt.FormatPlainError(err))
		if recordErr := storage.DB.Model(&model.SectHornBroadcast{}).
			Where("horn_id = ? AND status = ?", hornID, sectHornStatusSending).
			Update("last_error", textfmt.TruncateRunes(textfmt.FormatPlainError(err), 240)).Error; recordErr != nil {
			log.Printf("⚠️ 喇叭错误状态写入失败: horn=%s err=%s", textfmt.FormatPlainValue(hornID), textfmt.FormatPlainError(recordErr))
		}
		return
	}
	if !completed {
		return
	}
	receipt := fmt.Sprintf(
		"📣 %s投递结束。\n\n接收人数：%d\n成功送达：%d\n失败：%d\n送达未确认：%d\n\n未确认的消息可能已经送达，不会自动重复发送。失败通常表示对方尚未打开过 Bot、已屏蔽 Bot 或 Telegram 拒收；本次喇叭不自动退款。",
		sectHornTitle(broadcast.Scope), broadcast.RecipientCount,
		broadcast.SuccessCount, broadcast.FailedCount, broadcast.UncertainCount,
	)
	msg := tgbotapi.NewMessage(broadcast.SenderID, receipt)
	if _, err := telegram.SendNoAutoDelete(bot, msg); err != nil {
		log.Printf("⚠️ 喇叭回执发送失败: horn=%s sender=%d err=%s", textfmt.FormatPlainValue(hornID), broadcast.SenderID, textfmt.FormatTelegramSendError(err))
	}
}

func createSectHornBroadcast(tgUser *tgbotapi.User, scope string, rawContent string) (sectHornCreateResult, error) {
	if tgUser == nil {
		return sectHornCreateResult{}, storage.ErrTelegramUserMissing
	}

	content, err := validateSectHornContent(rawContent)
	if err != nil {
		return sectHornCreateResult{}, err
	}

	now := time.Now()
	result := sectHornCreateResult{}

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		var member model.SectMember
		if err := tx.Where("user_id = ?", tgUser.ID).First(&member).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrNotInSect
			}
			return err
		}
		if !canUpgradeSectAsset(member.Role) {
			return storage.ErrSectNoPermission
		}

		var sect model.Sect
		if err := tx.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
			return err
		}

		if err := checkSectHornCooldownTx(tx, scope, member.SectID, now); err != nil {
			return err
		}

		recipients, err := querySectHornRecipientsTx(tx, scope, member.SectID)
		if err != nil {
			return err
		}
		if len(recipients) == 0 {
			return storage.ErrSectHornNoRecipients
		}

		cost := sectHornCostForScope(scope)
		txType := sectHornPointType(scope)
		hornID := generateSectHornID(scope, tgUser.ID)
		desc := fmt.Sprintf("使用%s，消耗 %d 积分", sectHornTitle(scope), cost)
		if scope == sectHornScopeSect {
			desc = fmt.Sprintf("在宗门【%s】使用宗门喇叭，消耗 %d 积分", sectHornPointDescriptionSectName(sect.Name), cost)
		} else if scope == sectHornScopeWorld {
			desc = fmt.Sprintf("代表宗门【%s】使用世界喇叭，消耗 %d 积分", sectHornPointDescriptionSectName(sect.Name), cost)
		}

		if err := storage.ApplyPointDeltaInTx(
			tx,
			tgUser.ID,
			-cost,
			txType,
			desc,
			txType,
			hornID,
		); err != nil {
			return err
		}

		broadcast := model.SectHornBroadcast{
			HornID:         hornID,
			Scope:          scope,
			SectID:         member.SectID,
			SectName:       sect.Name,
			SenderID:       tgUser.ID,
			SenderName:     getTelegramNameForSect(tgUser),
			SenderRole:     member.Role,
			Cost:           cost,
			Content:        content,
			RecipientCount: len(recipients),
			Status:         sectHornStatusQueued,
			SubmittedAt:    now,
		}
		if err := createSectHornBroadcastInTx(tx, &broadcast); err != nil {
			return err
		}

		deliveries := make([]model.SectHornDelivery, 0, len(recipients))
		for _, recipient := range recipients {
			deliveries = append(deliveries, model.SectHornDelivery{
				HornID:   hornID,
				UserID:   recipient.UserID,
				UserName: recipient.UserName,
				Status:   sectHornDeliveryPending,
			})
		}
		if err := createSectHornDeliveriesInTx(tx, deliveries); err != nil {
			return err
		}

		txResult := sectHornCreateResult{
			HornID:         hornID,
			Scope:          scope,
			SectID:         member.SectID,
			SectName:       sect.Name,
			Cost:           cost,
			RecipientCount: len(recipients),
		}
		result = txResult
		return nil
	})

	if err != nil {
		return sectHornCreateResult{}, err
	}
	return result, nil
}

func validateSectHornContent(raw string) (string, error) {
	content := strings.TrimSpace(raw)
	if content == "" {
		return "", storage.ErrSectHornContentEmpty
	}
	runeCount := len([]rune(content))
	if runeCount < sectHornContentMinRunes {
		return "", storage.ErrSectHornContentShort
	}
	if runeCount > sectHornContentMaxRunes {
		return "", storage.ErrSectHornContentLong
	}
	if textfmt.ContainsDisallowedControl(content, false) {
		return "", storage.ErrSectHornControlChar
	}
	if sectHornLinkPattern.MatchString(content) {
		return "", storage.ErrSectHornLinkBlocked
	}
	return content, nil
}

func buildSectHornPreview(userID int64, scope string, content string, now time.Time) (sectHornPreview, error) {
	if scope != sectHornScopeSect && scope != sectHornScopeWorld {
		return sectHornPreview{}, storage.ErrSectHornInvalidScope
	}

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return sectHornPreview{}, storage.ErrNotInSect
		}
		return sectHornPreview{}, err
	}
	if !canUpgradeSectAsset(member.Role) {
		return sectHornPreview{}, storage.ErrSectNoPermission
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		return sectHornPreview{}, err
	}

	if err := checkSectHornCooldownTx(storage.DB, scope, member.SectID, now); err != nil {
		return sectHornPreview{}, err
	}

	recipients, err := querySectHornRecipientsTx(storage.DB, scope, member.SectID)
	if err != nil {
		return sectHornPreview{}, err
	}
	if len(recipients) == 0 {
		return sectHornPreview{}, storage.ErrSectHornNoRecipients
	}

	return sectHornPreview{
		Scope:          scope,
		SectID:         member.SectID,
		SectName:       sect.Name,
		SenderRole:     member.Role,
		Cost:           sectHornCostForScope(scope),
		RecipientCount: len(recipients),
		Content:        content,
	}, nil
}

func checkSectHornCooldownTx(tx *gorm.DB, scope string, sectID int64, now time.Time) error {
	switch scope {
	case sectHornScopeSect:
		return checkSectHornRecentTx(
			tx,
			"scope = ? AND sect_id = ?",
			[]interface{}{sectHornScopeSect, sectID},
			sectHornSectCooldown,
			now,
			"同一宗门宗门喇叭冷却中",
		)
	case sectHornScopeWorld:
		if err := checkSectHornRecentTx(
			tx,
			"scope = ? AND sect_id = ?",
			[]interface{}{sectHornScopeWorld, sectID},
			sectHornWorldSectCooldown,
			now,
			"同一宗门世界喇叭冷却中",
		); err != nil {
			return err
		}
		return checkSectHornRecentTx(
			tx,
			"scope = ?",
			[]interface{}{sectHornScopeWorld},
			sectHornWorldGlobalCooldown,
			now,
			"全服世界喇叭冷却中",
		)
	default:
		return storage.ErrSectHornInvalidScope
	}
}

func checkSectHornRecentTx(tx *gorm.DB, where string, args []interface{}, cooldown time.Duration, now time.Time, text string) error {
	var last model.SectHornBroadcast
	statuses := []string{sectHornStatusQueued, sectHornStatusSending, sectHornStatusCompleted}
	cutoff := now.Add(-cooldown)
	err := tx.
		Where(where, args...).
		Where("status IN ? AND created_at >= ?", statuses, cutoff).
		Order("created_at DESC").
		First(&last).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return &sectHornCooldownError{
		Until: last.CreatedAt.Add(cooldown),
		Text:  text,
	}
}

func querySectHornRecipientsTx(tx *gorm.DB, scope string, sectID int64) ([]sectHornRecipient, error) {
	var recipients []sectHornRecipient
	switch scope {
	case sectHornScopeSect:
		err := tx.Table("sect_members AS sm").
			Select("sm.user_id AS user_id, sm.user_name, u.display_name, u.nickname").
			Joins("JOIN users AS u ON u.telegram_id = sm.user_id AND u.deleted_at IS NULL").
			Where("sm.sect_id = ? AND sm.deleted_at IS NULL", sectID).
			Where("u.status = ? AND u.is_suspended = ?", "active", false).
			Order("sm.joined_at ASC").
			Scan(&recipients).Error
		for i := range recipients {
			r := &recipients[i]
			r.UserName = (model.User{TelegramID: r.UserID, DisplayName: r.DisplayName, Nickname: r.Nickname}).GroupDisplayLabelOr(r.UserName)
		}
		return dedupeSectHornRecipients(recipients), err
	case sectHornScopeWorld:
		err := tx.Model(&model.User{}).
			Select("telegram_id AS user_id, display_name, nickname").
			Where("abs_user_id <> ''").
			Where("status = ? AND is_suspended = ?", "active", false).
			Order("telegram_id ASC").
			Scan(&recipients).Error
		for i := range recipients {
			r := &recipients[i]
			r.UserName = (model.User{TelegramID: r.UserID, DisplayName: r.DisplayName, Nickname: r.Nickname}).GroupDisplayLabel()
		}
		return dedupeSectHornRecipients(recipients), err
	default:
		return nil, storage.ErrSectHornInvalidScope
	}
}

func dedupeSectHornRecipients(recipients []sectHornRecipient) []sectHornRecipient {
	if len(recipients) <= 1 {
		return recipients
	}
	seen := make(map[int64]bool, len(recipients))
	deduped := make([]sectHornRecipient, 0, len(recipients))
	for _, recipient := range recipients {
		if recipient.UserID == 0 || seen[recipient.UserID] {
			continue
		}
		seen[recipient.UserID] = true
		deduped = append(deduped, recipient)
	}
	return deduped
}

func sectHornCostForScope(scope string) int {
	if scope == sectHornScopeWorld {
		return worldHornCost
	}
	return sectHornCost
}

func sectHornPointType(scope string) string {
	if scope == sectHornScopeWorld {
		return "world_horn"
	}
	return "sect_horn"
}

func sectHornTitle(scope string) string {
	if scope == sectHornScopeWorld {
		return "世界喇叭"
	}
	return "宗门喇叭"
}

func sectHornConfirmText(scope string) string {
	if scope == sectHornScopeWorld {
		return "确认世界喇叭"
	}
	return "确认宗门喇叭"
}

func sectHornUsageText(scope string) string {
	if scope == sectHornScopeWorld {
		return fmt.Sprintf("用法："+textfmt.Copyable("世界喇叭 内容")+"\n消耗：%d 积分\n限制：宗主或长老可用，正文 %d-%d 字，暂不支持链接。", worldHornCost, sectHornContentMinRunes, sectHornContentMaxRunes)
	}
	return fmt.Sprintf("用法："+textfmt.Copyable("宗门喇叭 内容")+"\n消耗：%d 积分\n限制：宗主或长老可用，正文 %d-%d 字，暂不支持链接。", sectHornCost, sectHornContentMinRunes, sectHornContentMaxRunes)
}

func formatSectHornPreview(preview sectHornPreview) string {
	return fmt.Sprintf(
		"📣 %s预览\n\n宗门：%s\n职位：%s\n预计接收：%d 人\n消耗积分：%d\n\n正文：\n%s\n\n确认发送请回复："+textfmt.Copyable("%s")+"\n取消请回复："+textfmt.Copyable("取消"),
		sectHornTitle(preview.Scope),
		preview.SectName,
		getSectRoleText(preview.SenderRole),
		preview.RecipientCount,
		preview.Cost,
		preview.Content,
		sectHornConfirmText(preview.Scope),
	)
}

func formatSectHornDeliveryMessage(broadcast model.SectHornBroadcast) string {
	name := storage.GroupNameIn(storage.DB, broadcast.SenderID, broadcast.SenderName)
	name = textfmt.TelegramNameMention(broadcast.SenderID, name, textfmt.TelegramNameMaxUTF16)
	if broadcast.Scope == sectHornScopeWorld {
		return fmt.Sprintf(
			"🌍 世界喇叭｜%s\n来自：%s（%s）\n\n%s",
			broadcast.SectName,
			name,
			getSectRoleText(broadcast.SenderRole),
			broadcast.Content,
		)
	}

	return fmt.Sprintf(
		"📣 宗门喇叭｜%s\n来自：%s（%s）\n\n%s",
		broadcast.SectName,
		name,
		getSectRoleText(broadcast.SenderRole),
		broadcast.Content,
	)
}

func sectHornValidationMessage(err error) string {
	switch {
	case errors.Is(err, storage.ErrSectHornContentEmpty):
		return "正文不能为空。"
	case errors.Is(err, storage.ErrSectHornContentShort):
		return fmt.Sprintf("正文至少需要 %d 个字。", sectHornContentMinRunes)
	case errors.Is(err, storage.ErrSectHornContentLong):
		return fmt.Sprintf("正文最多 %d 个字。", sectHornContentMaxRunes)
	case errors.Is(err, storage.ErrSectHornControlChar):
		return "正文不能包含换行、制表符或其他控制字符。"
	case errors.Is(err, storage.ErrSectHornLinkBlocked):
		return "第一版喇叭暂不支持链接，请去掉网址或群链接。"
	default:
		return "正文格式不正确。"
	}
}

func sectHornActionErrorText(err error) string {
	var cooldownErr *sectHornCooldownError
	switch {
	case errors.As(err, &cooldownErr):
		remaining := time.Until(cooldownErr.Until)
		if remaining < 0 {
			remaining = 0
		}
		minutes := int(remaining.Minutes())
		if minutes < 1 && remaining > 0 {
			minutes = 1
		}
		return fmt.Sprintf("⏳ %s，还需等待约 %d 分钟。", cooldownErr.Text, minutes)
	case errors.Is(err, storage.ErrNotInSect):
		return "❌ 您当前没有加入宗门。"
	case errors.Is(err, storage.ErrSectNoPermission):
		return "❌ 只有宗主或长老可以使用喇叭。"
	case errors.Is(err, storage.ErrPointsNotEnough):
		return "❌ 您的积分不足，喇叭发送失败。"
	case errors.Is(err, storage.ErrUserNotFound):
		return "❌ 未检测到您的积分账户，请先签到或完成注册绑定。"
	case errors.Is(err, storage.ErrSectHornNoRecipients):
		return "❌ 当前没有可通知的目标道友。"
	case errors.Is(err, storage.ErrSectHornInvalidScope):
		return "❌ 喇叭类型不正确。"
	case errors.Is(err, storage.ErrSectHornContentEmpty),
		errors.Is(err, storage.ErrSectHornContentShort),
		errors.Is(err, storage.ErrSectHornContentLong),
		errors.Is(err, storage.ErrSectHornControlChar),
		errors.Is(err, storage.ErrSectHornLinkBlocked):
		return "❌ " + sectHornValidationMessage(err)
	default:
		log.Printf("❌ 喇叭操作失败: err=%s", textfmt.FormatPlainError(err))
		return "❌ 喇叭发送失败，请稍后重试。"
	}
}

func generateSectHornID(scope string, userID int64) string {
	prefix := "sect"
	if scope == sectHornScopeWorld {
		prefix = "world"
	}
	return fmt.Sprintf("%s-horn-%d-%s", prefix, userID, security.GenerateRandomCode(10))
}
