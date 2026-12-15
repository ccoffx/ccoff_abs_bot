package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleSetServerLines() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if len([]rune(text)) > 4000 {
		telegram.ReplyText(bot, chatID, "❌ 线路配置内容过长，请控制在 4000 字以内。")
		return
	}

	session.SetTemp("server_lines_content", text)
	r.handleSetServerLinesReason()
}

func (r privateRequest) handleSetServerLinesReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	lines := session.GetTemp("server_lines_content")
	if len([]rune(lines)) > 4000 {
		telegram.ReplyText(bot, chatID, "❌ 线路配置会话状态异常或内容过长，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("server_lines_reason", reason)
	session.SetStep("WAITING_CONFIRM_SET_SERVER_LINES")
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **线路配置二次确认**\n\n内容长度：`%d` 字\n\n内容预览：\n%s\n原因：`%s`\n\n确认更新请回复：`确认设置线路`\n取消请回复：`取消`",
		len([]rune(lines)),
		textfmt.EscapeMarkdown(textfmt.TruncateRunes(lines, 800)),
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmSetServerLines() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认设置线路" {
		telegram.ReplyText(bot, chatID, "🛑 已取消设置线路。")
		telegram.ClearSession(userID)
		return
	}

	lines := session.GetTemp("server_lines_content")
	reason := session.GetTemp("server_lines_reason")
	if len([]rune(lines)) > 4000 {
		telegram.ReplyText(bot, chatID, "❌ 线路配置会话状态异常或内容过长，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}

	validatedLines, ok := storage.ValidateServerLinesContent(lines)
	if !ok {
		telegram.ReplyText(bot, chatID, "❌ 线路配置会话状态异常或内容不符合要求，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}
	lines = validatedLines

	if _, _, err := setServerLinesWithAudit(userID, lines, reason); err != nil {
		log.Printf("⚠️ 更新线路配置失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 线路配置更新失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, "✅ **线路配置已成功更新！**")
	telegram.ClearSession(userID)
}

func (r privateRequest) handleBackupReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	prepareBackupConfirmation(bot, chatID, userID, session)
}

func (r privateRequest) handleConfirmBackup() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认备份" {
		telegram.ReplyText(bot, chatID, "🛑 已取消手动备份。")
		telegram.ClearSession(userID)
		return
	}

	reason := session.GetTemp("backup_reason")
	if _, ok := storage.ValidateAdminReason(reason); !ok {
		telegram.ReplyText(bot, chatID, "❌ 备份会话状态异常，已中止。请重新发起备份流程。")
		telegram.ClearSession(userID)
		return
	}
	if config.AppConfig == nil || config.AppConfig.BackupGroupID == 0 {
		telegram.ReplyText(bot, chatID, "⚠️ 系统环境变量中尚未配置 `BACKUP_GROUP_ID`，无法发送。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, "⏳ 正在打包加密数据库备份并发送到备份群组...")
	go activity.BackupDatabaseToTelegram(bot, userID, reason)
	telegram.ClearSession(userID)
}

func (r privateRequest) handleManagePointsId() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	tgtID, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		telegram.ReplyText(bot, chatID, "格式错误，请输入纯数字 TG ID：")
		return
	}

	var tUser model.User
	if err := storage.DB.Where("telegram_id = ?", tgtID).First(&tUser).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 目标未查到记录。")
		telegram.ClearSession(userID)
		return
	} else if err != nil {
		log.Printf("⚠️ 调账目标用户读取失败: actor=%d target=%d err=%s", userID, tgtID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 目标用户读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("tgt_uid", text)
	session.SetStep("WAITING_MANAGE_POINTS_VAL")
	telegram.ReplyText(bot, chatID, "🔢 请输入增减的积分数值。\n\n限制：\n- 单次最多 `5000` 积分\n- 每个超级管理员每日累计最多 `20000` 积分\n\n增加输入正数，如 `100`；扣除输入负数，如 `-50`。")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleManagePointsVal() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	val, err := strconv.Atoi(text)
	if err != nil || val == 0 {
		telegram.ReplyText(bot, chatID, "格式错误，请输入非 0 整数：")
		return
	}

	if storage.AdminAdjustSingleLimitExceeded(val) {
		telegram.ReplyText(bot, chatID, "❌ 单次调账不能超过 5000 积分。")
		return
	}

	todayTotal, err := getTodayAuditDeltaTotal(userID, "ADJUST_POINTS")
	if err != nil {
		log.Printf("⚠️ 调账额度查询失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 调账额度暂时无法读取，请稍后再试。")
		telegram.ClearSession(userID)
		return
	}
	if storage.AdminAdjustDailyLimitExceeded(todayTotal, val) {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("❌ 今日调账额度不足。\n\n今日已累计调整：`%d`\n本次申请：`%d`\n每日上限：`20000`", todayTotal, storage.AbsInt(val)))
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("points_delta", strconv.Itoa(val))
	r.handleManagePointsReason()
}

func (r privateRequest) handleManagePointsReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	tID, err := strconv.ParseInt(session.GetTemp("tgt_uid"), 10, 64)
	if err != nil || tID == 0 {
		telegram.ReplyText(bot, chatID, "❌ 调账会话状态异常，已中止。请重新发起调账流程。")
		telegram.ClearSession(userID)
		return
	}
	val, err := strconv.Atoi(session.GetTemp("points_delta"))
	if err != nil || val == 0 || storage.AdminAdjustSingleLimitExceeded(val) {
		telegram.ReplyText(bot, chatID, "❌ 调账数值状态异常，已中止。请重新发起调账流程。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("points_reason", reason)
	session.SetStep("WAITING_CONFIRM_MANAGE_POINTS")

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **调账二次确认**\n\n目标用户：%s\nTG ID：`%d`\n变动积分：`%+d`\n原因：`%s`\n\n确认执行请回复：`确认调账`\n取消请回复：`取消`",
		textfmt.TelegramNameMention(tID, storage.GroupNameIn(storage.DB, tID, ""), textfmt.TelegramNameMaxUTF16),
		tID,
		val,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmManagePoints() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认调账" {
		telegram.ReplyText(bot, chatID, "🛑 已取消调账。")
		telegram.ClearSession(userID)
		return
	}

	tID, err := strconv.ParseInt(session.GetTemp("tgt_uid"), 10, 64)
	if err != nil || tID == 0 {
		telegram.ReplyText(bot, chatID, "❌ 调账会话状态异常，已中止。请重新发起调账流程。")
		telegram.ClearSession(userID)
		return
	}

	val, err := strconv.Atoi(session.GetTemp("points_delta"))
	if err != nil || val == 0 || storage.AdminAdjustSingleLimitExceeded(val) {
		telegram.ReplyText(bot, chatID, "❌ 调账数值状态异常，已中止。请重新发起调账流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("points_reason")

	var beforePoints int
	var afterPoints int
	var actualDelta int
	var targetName string

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		todayTotal, err := storage.GetTodayAuditDeltaTotalTx(tx, userID, "ADJUST_POINTS")
		if err != nil {
			return err
		}
		if storage.AdminAdjustDailyLimitExceeded(todayTotal, val) {
			return fmt.Errorf("%w:%d", storage.ErrDailyAdjustLimitExceeded, todayTotal)
		}

		var tUser model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("telegram_id = ?", tID).
			First(&tUser).Error; err != nil {
			return err
		}

		beforePoints = tUser.Points
		targetName = tUser.Username

		afterPoints, err = storage.CheckedPointSum(beforePoints, val)
		if err != nil {
			return err
		}
		if afterPoints < 0 {
			afterPoints = 0
		}

		actualDelta = afterPoints - beforePoints
		if actualDelta == 0 {
			return storage.ErrAdjustNoEffect
		}

		if err := storage.ApplyPointDeltaInTx(
			tx,
			tID,
			actualDelta,
			"admin_adjust",
			fmt.Sprintf("管理员调账：%s", textfmt.FormatPlainValue(reason)),
			"admin_adjust",
			fmt.Sprintf("%d", userID),
		); err != nil {
			return err
		}

		return storage.WriteAuditLogInTx(
			tx,
			userID,
			"ADJUST_POINTS",
			fmt.Sprintf("%d", tID),
			actualDelta,
			fmt.Sprintf("用户 %s(%d) 积分从 %d 调整为 %d，申请变动 %+d，实际变动 %+d，原因：%s", textfmt.FormatPlainValue(targetName), tID, beforePoints, afterPoints, val, actualDelta, textfmt.FormatPlainValue(reason)),
		)
	})

	if err != nil {
		if errors.Is(err, storage.ErrDailyAdjustLimitExceeded) {
			telegram.ReplyText(bot, chatID, "❌ 今日调账额度不足，每个超级管理员每日累计最多 `20000` 积分。")
		} else if errors.Is(err, storage.ErrPointOverflow) {
			telegram.ReplyText(bot, chatID, "❌ 调账后积分将超出余额上限，本次未调整。")
		} else if errors.Is(err, storage.ErrAdjustNoEffect) {
			telegram.ReplyText(bot, chatID, "❌ 本次调账不会产生实际积分变化。")
		} else {
			telegram.ReplyText(bot, chatID, "❌ 调账失败，目标用户可能不存在。")
		}
		telegram.ClearSession(userID)
		return
	}
	telegram.ReplyText(bot, chatID, fmt.Sprintf("🛠️ **调账成功！**\n%s 的积分从 `%d` 变更为 `%d`。\n实际变动：`%+d`。\nTG ID：`%d`", textfmt.TelegramNameMention(tID, storage.GroupNameIn(storage.DB, tID, ""), textfmt.TelegramNameMaxUTF16), beforePoints, afterPoints, actualDelta, tID))
	telegram.ReplyText(bot, tID, fmt.Sprintf("🔔 **系统账务通知**\n管理员调整了您的积分。\n\n积分变动：`%+d`\n变动后余额：`%d`\n原因：`%s`", actualDelta, afterPoints, textfmt.EscapeMarkdown(reason)))
	telegram.ClearSession(userID)

}
