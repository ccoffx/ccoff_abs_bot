package books

import (
	"fmt"
	"log"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

// 求书工单滞留巡检。
//
// 业务规则（已确认）：
//   - pending   超 24h 无人接单 → 提醒所有管理员（最多 2 次），不自动收尾；
//   - claimed   超 48h 未处理   → 提醒接单人（最多 2 次），不自动收尾；
//   - need_info 超 24h 用户未补充 → 提醒用户（一次）；
//     超 48h 仍未补充 → 自动取消并按 CostPaid 退还积分（RefundedAt 幂等防重复退款）。
//
// 巡检由后台调度器每小时触发一次（见 runBookRequestStalePatrolIfNeeded），
// 提醒次数用 RemindCount 去重（状态转移时重置），按实际到期时间排序。
var (
	bookRequestStalePatrolMu      sync.Mutex
	bookRequestStalePatrolRunning bool
	bookRequestStalePatrolLastRun time.Time
)

func RunBookRequestStalePatrolIfNeeded(bot *tgbotapi.BotAPI, now time.Time) {
	if bot == nil || storage.DB == nil || config.AppConfig == nil {
		return
	}

	bookRequestStalePatrolMu.Lock()
	if bookRequestStalePatrolRunning || now.Sub(bookRequestStalePatrolLastRun) < bookRequestStalePatrolInterval {
		bookRequestStalePatrolMu.Unlock()
		return
	}
	bookRequestStalePatrolRunning = true
	bookRequestStalePatrolLastRun = now
	bookRequestStalePatrolMu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			log.Printf("⚠️ 求书工单滞留巡检 panic，已恢复: panic=%s", textfmt.FormatPlainValue(r))
		}
		bookRequestStalePatrolMu.Lock()
		bookRequestStalePatrolRunning = false
		bookRequestStalePatrolMu.Unlock()
	}()

	patrolStalePendingBookRequests(bot, now)
	patrolStaleClaimedBookRequests(bot, now)
	patrolStaleNeedInfoBookRequests(bot, now)
}

// patrolStalePendingBookRequests 待接单超时的工单：向管理员发送汇总提醒（不自动收尾）。
func patrolStalePendingBookRequests(bot *tgbotapi.BotAPI, now time.Time) {
	var reqs []model.BookRequest
	if err := dueReminders(storage.DB, now, bookRequestStatusPending, bookRequestPendingRemindAfter, bookRequestPendingRemindMaxCount).
		Limit(20).
		Find(&reqs).Error; err != nil {
		log.Printf("⚠️ 求书工单滞留巡检读取失败: stage=pending err=%s", textfmt.FormatPlainError(err))
		return
	}

	due := filterBookRequestsDueForRemind(reqs, now, bookRequestPendingRemindAfter)
	if len(due) == 0 {
		return
	}

	builder := fmt.Sprintf("⏰ 求书工单滞留提醒\n\n以下工单已超过 %s 无人接单：\n", formatBookRequestDurationText(bookRequestPendingRemindAfter))
	names := storage.LoadGroupNames(storage.DB, due, func(req model.BookRequest) int64 { return req.UserID })
	for _, req := range due {
		createdText := req.CreatedAt.Format("2006-01-02 15:04")
		builder += fmt.Sprintf("• #%d  %s（提交于 %s）\n", req.ID, textfmt.TelegramNameMention(req.UserID, names.Or(req.UserID, req.UserName), bookRequestNameMaxUTF16), createdText)
	}
	builder += "\n请及时接单处理，避免用户久等。"

	delivered := false
	adminIDs := collectBookRequestAdminIDs()
	for adminID := range adminIDs {
		if _, err := telegram.SendAutoDelete(bot, tgbotapi.NewMessage(adminID, builder)); err == nil {
			delivered = true
		} else {
			log.Printf("管理员提醒失败: %s", textfmt.FormatTelegramSendError(err))
		}
	}

	for _, req := range due {
		if !delivered {
			deferReminder(req, now, nil)
			continue
		}
		if err := markBookRequestReminded(req, now, "stale_remind_pending"); err != nil {
			log.Printf("⚠️ 求书工单滞留提醒标记失败: stage=pending req=%d err=%s", req.ID, textfmt.FormatPlainError(err))
		}
	}
}

// patrolStaleClaimedBookRequests 已接单但长期未处理的工单：提醒接单人（不自动收尾）。
func patrolStaleClaimedBookRequests(bot *tgbotapi.BotAPI, now time.Time) {
	var reqs []model.BookRequest
	if err := dueReminders(storage.DB, now, bookRequestStatusClaimed, bookRequestClaimedRemindAfter, bookRequestClaimedRemindMaxCount).
		Limit(20).
		Find(&reqs).Error; err != nil {
		log.Printf("⚠️ 求书工单滞留巡检读取失败: stage=claimed err=%s", textfmt.FormatPlainError(err))
		return
	}

	due := filterBookRequestsDueForRemind(reqs, now, bookRequestClaimedRemindAfter)
	if len(due) == 0 {
		return
	}

	for _, req := range due {
		notifyID := req.AssigneeID
		if notifyID == 0 {
			continue
		}
		text := fmt.Sprintf(
			"⏰ 求书工单 #%d 已接单超过 %s 未处理。\n\n用户已支付积分，请尽快跟进处理。",
			req.ID,
			formatBookRequestDurationText(bookRequestClaimedRemindAfter))
		if _, err := telegram.SendAutoDelete(bot, tgbotapi.NewMessage(notifyID, text)); err != nil {
			deferReminder(req, now, err)
			continue
		}

		if err := markBookRequestReminded(req, now, "stale_remind_claimed"); err != nil {
			log.Printf("⚠️ 求书工单滞留提醒标记失败: stage=claimed req=%d err=%s", req.ID, textfmt.FormatPlainError(err))
		}
	}
}

// patrolStaleNeedInfoBookRequests 需补充信息超时的工单：先提醒用户，宽限期后自动取消并退款。
func patrolStaleNeedInfoBookRequests(bot *tgbotapi.BotAPI, now time.Time) {
	remindCutoffBegin := now.Add(-bookRequestNeedInfoCancelAfter)
	// 提醒：超过 24h 未补充、尚未提醒过、且还没到自动取消时间（避免与取消消息重复轰炸）。
	var remindReqs []model.BookRequest
	if err := dueReminders(storage.DB, now, BookRequestStatusNeedInfo, bookRequestNeedInfoRemindAfter, 1).
		Where(actionDay+" >= julianday(?)", remindCutoffBegin).
		Limit(20).Find(&remindReqs).Error; err != nil {
		log.Printf("⚠️ 求书工单滞留巡检读取失败: stage=need_info_remind err=%s", textfmt.FormatPlainError(err))
		return
	}

	for _, req := range remindReqs {
		text := fmt.Sprintf(
			"❓ 你的求书 #%d 需要补充信息已超过 %s：\n\n%s\n\n请在北京时间 %s 前直接回复补充内容，否则工单将自动取消并退还积分。",
			req.ID,
			formatBookRequestDurationText(bookRequestNeedInfoRemindAfter),
			DisplayBookRequestText(req.AdminNote, "请补充更详细的信息"),
			req.LastActionAt.Add(bookRequestNeedInfoCancelAfter).In(storage.DailyOperationsLocation).Format("2006-01-02 15:04"))
		if _, err := telegram.SendAutoDeleteLiteral(bot, tgbotapi.NewMessage(req.UserID, text)); err != nil {
			deferReminder(req, now, err)
			continue
		}

		if req.AssigneeID != 0 {
			telegram.SendPlainText(bot, req.AssigneeID, fmt.Sprintf(
				"⏰ 求书 #%d 已要求补充信息超过 %s，用户仍未回复，已向用户发送提醒。",
				req.ID,
				formatBookRequestDurationText(bookRequestNeedInfoRemindAfter),
			))
		}

		if err := markBookRequestReminded(req, now, "stale_remind_need_info"); err != nil {
			log.Printf("⚠️ 求书工单滞留提醒标记失败: stage=need_info req=%d err=%s", req.ID, textfmt.FormatPlainError(err))
		}
	}

	// 自动取消：超过 48h 未补充（无论是否提醒成功），取消并退还积分。
	var cancelCutoff = now.Add(-bookRequestNeedInfoCancelAfter)
	var staleReqs []model.BookRequest
	if err := storage.DB.
		Where("status = ? AND "+actionDay+" < julianday(?)", BookRequestStatusNeedInfo, cancelCutoff).
		Order(actionDay + " ASC, id").
		Limit(20).
		Find(&staleReqs).Error; err != nil {
		log.Printf("⚠️ 求书工单滞留巡检读取失败: stage=need_info_cancel err=%s", textfmt.FormatPlainError(err))
		return
	}

	for _, req := range staleReqs {
		autoCancelStaleNeedInfoBookRequest(bot, req, now)
	}
}

// autoCancelStaleNeedInfoBookRequest need_info 超时自动取消 + 退款（单工单事务）。
func autoCancelStaleNeedInfoBookRequest(bot *tgbotapi.BotAPI, req model.BookRequest, now time.Time) {
	oldStatus := req.Status
	cancelled := false
	refunded := 0

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.BookRequest{}).
			Where("id = ? AND status = ? AND "+actionDay+" < julianday(?)", req.ID, BookRequestStatusNeedInfo, now.Add(-bookRequestNeedInfoCancelAfter)).
			Updates(map[string]interface{}{
				"status": BookRequestStatusCancelled,
				// 展示用取消来源（同用户取消，admin_name 无逻辑依赖）。
				"admin_name":   "系统超时取消",
				"completed_at": &now,
			})
		if res.Error != nil {
			return fmt.Errorf("book request auto cancel update failed: %s", textfmt.FormatPlainError(res.Error))
		}
		if res.RowsAffected == 0 {
			return nil
		}
		cancelled = true

		amount, err := RefundBookRequestInTx(tx, &req, 0, "system", "need_info timeout auto cancel", now)
		if err != nil {
			return err
		}
		refunded = amount

		if err := CreateBookRequestLogInTx(tx, req.ID, 0, "system", "auto_cancel", oldStatus, BookRequestStatusCancelled, "need_info timeout auto cancel"); err != nil {
			return err
		}
		return storage.WriteAuditLogInTx(tx, 0, "AUTO_CANCEL_BOOK_REQUEST", fmt.Sprintf("%d", req.ID), 0, "book request auto cancelled; reason=need_info timeout")
	})
	if err != nil {
		log.Printf("⚠️ 求书工单超时自动取消失败: req=%d err=%s", req.ID, textfmt.FormatPlainError(err))
		return
	}
	if !cancelled {
		return
	}

	var updatedReq model.BookRequest
	if err := storage.DB.Where("id = ?", req.ID).First(&updatedReq).Error; err != nil {
		log.Printf("⚠️ 求书工单超时取消后读取失败: req=%d err=%s", req.ID, textfmt.FormatPlainError(err))
		updatedReq = req
		updatedReq.Status = BookRequestStatusCancelled
	}

	RefreshStoredBookRequestAdminMessage(bot, updatedReq, true, 0, 0)

	refundText := "本次取消未产生积分退还。"
	if refunded > 0 {
		refundText = fmt.Sprintf("已退还 %d 积分。", refunded)
	}
	telegram.SendPlainText(bot, updatedReq.UserID, fmt.Sprintf(
		"📚 你的求书 #%d 因长时间未补充信息已自动取消。\n\n%s\n如仍需要该书，补充后可重新提交求书工单。",
		req.ID,
		refundText,
	))

	if updatedReq.AssigneeID != 0 {
		telegram.SendPlainText(bot, updatedReq.AssigneeID, fmt.Sprintf(
			"📚 求书 #%d 因用户长时间未补充信息已自动取消。%s",
			req.ID,
			refundText,
		))
	}

	log.Printf("✅ 求书工单超时自动取消完成: req=%d refunded=%d", req.ID, refunded)
}

// filterBookRequestsDueForRemind 按“阈值 × (已提醒次数+1)”过滤真正到期的工单，
// 让第 1/2 次提醒之间保持等间隔。
func filterBookRequestsDueForRemind(reqs []model.BookRequest, now time.Time, remindAfter time.Duration) []model.BookRequest {
	var due []model.BookRequest
	for _, req := range reqs {
		dueAt := req.LastActionAt.Add(remindAfter * time.Duration(req.RemindCount+1))
		if now.After(dueAt) {
			due = append(due, req)
		}
	}
	return due
}

// markBookRequestReminded 记录一次滞留提醒（条件更新防并发重复计数）。
func markBookRequestReminded(req model.BookRequest, now time.Time, action string) error {
	changed, err := updateReminderSnapshot(storage.DB, req, map[string]interface{}{
		"remind_count":    req.RemindCount + 1,
		"last_remind_at":  &now,
		"remind_retry_at": nil,
	})
	if err != nil || !changed {
		return err
	}
	createBookRequestLog(req.ID, 0, "system", action, req.Status, req.Status, fmt.Sprintf("stale reminder #%d", req.RemindCount+1))
	return nil
}

// formatBookRequestDurationText 时长的人性化文案（巡检提示用）。
func formatBookRequestDurationText(d time.Duration) string {
	hours := int(d.Hours())
	if hours >= 24 && hours%24 == 0 {
		return fmt.Sprintf("%d 天", hours/24)
	}
	return fmt.Sprintf("%d 小时", hours)
}

// Match go-sqlite3's DATETIME decoding for integer seconds and milliseconds.
// Text timestamps retain SQLite's UTC/offset handling. Only pass fixed column names.
func requestDaySQL(column string) string {
	return fmt.Sprintf(`(CASE WHEN typeof(%[1]s) = 'integer' THEN
        julianday(CASE WHEN %[1]s BETWEEN -1000000000000 AND 1000000000000
                       THEN %[1]s ELSE %[1]s / 1000.0 END, 'unixepoch')
        ELSE julianday(%[1]s) END)`, column)
}

var (
	actionDay = requestDaySQL("last_action_at")
	retryDay  = requestDaySQL("remind_retry_at")
)

func dueReminders(db *gorm.DB, now time.Time, status string, interval time.Duration, limit int) *gorm.DB {
	q := db.Where("status = ? AND remind_count < ?", status, limit).
		Where("remind_retry_at IS NULL OR "+retryDay+" <= julianday(?)", now)
	if status == bookRequestStatusClaimed {
		q = q.Where("assignee_id <> 0")
	}
	days := interval.Hours() / 24
	deadline := actionDay + " + (remind_count + 1) * ?"
	// New and retried requests share one timeline. A retry cannot move ahead
	// of its original deadline, nor can new NULL retries always outrank it.
	return q.Where(deadline+" < julianday(?)", days, now).
		Order(clause.OrderBy{Expression: clause.Expr{
			SQL:  "MAX(" + deadline + ", COALESCE(" + retryDay + ", 0)), id",
			Vars: []any{days},
		}})
}

// Compare the decoded instant at Go precision, then use the original stored
// representation for the atomic update. julianday would lose sub-ms changes.
func updateReminderSnapshot(db *gorm.DB, req model.BookRequest, updates map[string]any) (bool, error) {
	var current struct {
		LastActionAt time.Time
		Stored       string
	}
	result := db.Model(&model.BookRequest{}).Select("last_action_at, CAST(last_action_at AS TEXT) AS stored").Where("id=?", req.ID).Limit(1).Find(&current)
	if result.Error != nil || result.RowsAffected == 0 || !current.LastActionAt.Equal(req.LastActionAt) {
		return false, result.Error
	}
	write := db.Model(&model.BookRequest{}).
		Where("id=? AND status=? AND remind_count=? AND last_action_at=?", req.ID, req.Status, req.RemindCount, current.Stored).
		Updates(updates)
	return write.RowsAffected > 0, write.Error
}

func deferReminder(req model.BookRequest, now time.Time, cause error) {
	retry := now.Add(time.Hour)
	if telegram.IsForbidden(cause) {
		retry = now.Add(24 * time.Hour)
	}
	if cause != nil {
		log.Printf("求书提醒失败: req=%d err=%s", req.ID, textfmt.FormatTelegramSendError(cause))
	}
	if _, err := updateReminderSnapshot(storage.DB, req, map[string]any{"remind_retry_at": retry}); err != nil {
		log.Printf("求书提醒重试时间保存失败: %v", err)
	}
}
