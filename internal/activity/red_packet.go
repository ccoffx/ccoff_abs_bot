package activity

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"
	"unicode/utf16"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const redPacketGrabMaxAttempts = 8

// A Boss participation belongs to the ABS identity recorded when joining.
// Unbinding or recreating the Telegram user's account does not transfer its
// packet eligibility to another ABS account. Version 0 keeps the original
// participation-only rule for already-issued packets.
const bossPacketEligibleParticipantSQL = `EXISTS (
	SELECT 1 FROM world_boss_participants AS p
	JOIN users AS u ON u.telegram_id = p.user_id AND u.deleted_at IS NULL
	WHERE p.boss_id = red_packets.ref_id AND p.user_id = ?
	AND p.deleted_at IS NULL AND p.abs_user_id <> ''
	AND (COALESCE(red_packets.claim_rule_version, 0) = 0
	     OR (p.damage >= 3 AND p.is_rewarded = 1))
	AND u.abs_user_id = p.abs_user_id AND u.status = 'active'
)`

type redPacketGrabResult struct {
	Packet model.RedPacket
	Points int
}

func ValidRedPacketCount(count int) bool {
	return count >= 3 && count <= 100
}

func applyRedPacketClaimScopeFilter(query *gorm.DB, userID int64) *gorm.DB {
	if query == nil {
		return query
	}
	return query.Where(
		"(COALESCE(red_packets.claim_scope, '') = '' OR (red_packets.claim_scope = ? AND "+bossPacketEligibleParticipantSQL+"))",
		storage.RedPacketClaimScopeWorldBossParticipant,
		userID,
	)
}

func hasActiveIneligibleWorldBossRedPacketTx(tx *gorm.DB, userID int64, prefix string) (bool, error) {
	if tx == nil || userID == 0 {
		return false, nil
	}

	var count int64
	err := tx.Model(&model.RedPacket{}).
		Where("left_count > ? AND is_finished = ? AND id LIKE ?", 0, false, prefix+"%").
		Where("created_at > ?", time.Now().Add(-storage.RedPacketLifetime)).
		Where("claim_scope = ?", storage.RedPacketClaimScopeWorldBossParticipant).
		Where("id NOT IN (?)", tx.Model(&model.RedPacketGrab{}).
			Select("packet_id").
			Where("user_id = ?", userID)).
		Where("NOT "+bossPacketEligibleParticipantSQL, userID).
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func hasActiveIneligibleWorldBossRedPacket(userID int64, prefix string) (bool, error) {
	return hasActiveIneligibleWorldBossRedPacketTx(storage.DB, userID, prefix)
}

func claimableRedPacketQuery(tx *gorm.DB, userID int64, prefix string) *gorm.DB {
	if tx == nil {
		return tx
	}
	query := tx.
		Where("left_count > ? AND is_finished = ? AND id LIKE ?", 0, false, prefix+"%").
		Where("created_at > ?", time.Now().Add(-storage.RedPacketLifetime)).
		Where("id NOT IN (?)", tx.Model(&model.RedPacketGrab{}).
			Select("packet_id").
			Where("user_id = ?", userID)).
		Order("created_at asc")
	return applyRedPacketClaimScopeFilter(query, userID)
}

func executeRedPacketGrabWithRetry(userID int64, safeName string, prefix string) (redPacketGrabResult, error) {
	var result redPacketGrabResult
	var lastErr error

	for attempt := 1; attempt <= redPacketGrabMaxAttempts; attempt++ {
		var attemptResult redPacketGrabResult
		err := storage.DB.Transaction(func(tx *gorm.DB) error {
			packet, points, err := grabRedPacketInTx(tx, userID, safeName, prefix)
			if err != nil {
				return err
			}

			attemptResult = redPacketGrabResult{
				Packet: packet,
				Points: points,
			}
			return nil
		})
		if err == nil {
			attemptResult.Packet.LeftCount--
			attemptResult.Packet.LeftPoints -= attemptResult.Points
			if attemptResult.Packet.LeftCount <= 0 {
				attemptResult.Packet.LeftCount = 0
				attemptResult.Packet.IsFinished = true
			}
			return attemptResult, nil
		}

		lastErr = err
		if !isRetryableRedPacketGrabError(err) {
			return result, err
		}
		if attempt < redPacketGrabMaxAttempts {
			time.Sleep(redPacketGrabRetryDelay(attempt))
		}
	}

	if lastErr == nil {
		lastErr = storage.ErrConcurrentRedPacketGrabRetry
	}
	return result, fmt.Errorf("%w: %s", storage.ErrConcurrentRedPacketGrabRetry, textfmt.FormatPlainError(lastErr))
}

func createRedPacketGrabInTx(tx *gorm.DB, grab *model.RedPacketGrab) error {
	if tx == nil || grab == nil {
		return fmt.Errorf("RED_PACKET_GRAB_INVALID")
	}
	entry := *grab
	entry.GrabberName = textfmt.FormatPlainValue(entry.GrabberName)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("RED_PACKET_GRAB_CREATE_MISSED")
	}
	return nil
}

func grabRedPacketInTx(tx *gorm.DB, userID int64, safeName string, prefix string) (model.RedPacket, int, error) {
	var packet model.RedPacket
	// 选取最早一个“本用户尚未领取”的有效红包。
	// 之前固定取最早红包再判重，会导致同时存在多个红包时，
	// 已领过最早那个的用户被判 errAlreadyGrabbed 而无法领取较新的红包，
	// 直到最早的红包被抢空。这里用子查询排除已领取的红包修复该锁死。
	query := claimableRedPacketQuery(tx, userID, prefix)
	if err := query.First(&packet).Error; err != nil {
		return model.RedPacket{}, 0, err
	}

	var grabRecord model.RedPacketGrab
	if err := tx.Where("packet_id = ? AND user_id = ?", packet.ID, userID).First(&grabRecord).Error; err == nil {
		return model.RedPacket{}, 0, storage.ErrAlreadyGrabbed
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return model.RedPacket{}, 0, err
	}

	if packet.LeftCount <= 0 || packet.LeftPoints <= 0 || packet.LeftPoints < packet.LeftCount {
		return model.RedPacket{}, 0, fmt.Errorf("red packet balance inconsistent: packet=%s left_count=%d left_points=%d", packet.ID, packet.LeftCount, packet.LeftPoints)
	}

	grabPoints := 0
	if packet.LeftCount == 1 {
		grabPoints = packet.LeftPoints
	} else {
		max := (packet.LeftPoints / packet.LeftCount) * 2
		if max <= 1 {
			max = 2
		}
		nBig, err := rand.Int(rand.Reader, big.NewInt(int64(max-1)))
		if err != nil {
			return model.RedPacket{}, 0, storage.ErrRandomFailed
		}
		grabPoints = int(nBig.Int64()) + 1
		if grabPoints >= packet.LeftPoints {
			grabPoints = packet.LeftPoints - packet.LeftCount + 1
		}
	}
	if grabPoints <= 0 {
		return model.RedPacket{}, 0, fmt.Errorf("red packet grab points invalid: packet=%s points=%d", packet.ID, grabPoints)
	}

	updateData := map[string]interface{}{
		"left_count":  gorm.Expr("left_count - 1"),
		"left_points": gorm.Expr("left_points - ?", grabPoints),
	}

	if packet.LeftCount == 1 {
		updateData["is_finished"] = true
	}

	// CAS 条件同时检查 left_count、left_points 和 is_finished。
	// 只要红包状态被其他并发请求改过，本次事务回滚，由外层重新选包重试。
	res := tx.Model(&model.RedPacket{}).
		Where("id = ? AND left_count = ? AND left_points = ? AND is_finished = ?", packet.ID, packet.LeftCount, packet.LeftPoints, false).
		Where("created_at > ?", time.Now().Add(-storage.RedPacketLifetime)).
		Updates(updateData)

	if res.Error != nil {
		return model.RedPacket{}, 0, res.Error
	}

	if res.RowsAffected == 0 {
		return model.RedPacket{}, 0, storage.ErrConcurrentRedPacketGrabRetry
	}

	if err := createRedPacketGrabInTx(tx, &model.RedPacketGrab{
		PacketID:    packet.ID,
		UserID:      userID,
		GrabberName: safeName,
		Points:      grabPoints,
		GrabbedAt:   time.Now(),
	}); err != nil {
		// 如果唯一索引触发，说明用户已经抢过。
		// 返回 ALREADY_GRABBED，事务会自动回滚前面的红包扣减。
		if storage.IsUniqueConstraintError(err) {
			return model.RedPacket{}, 0, storage.ErrAlreadyGrabbed
		}
		return model.RedPacket{}, 0, err
	}

	if err := storage.ApplyPointDeltaInTx(
		tx,
		userID,
		grabPoints,
		"redpacket_grab",
		fmt.Sprintf("抢到红包 %s，获得 %d 积分", packet.ID, grabPoints),
		"redpacket",
		packet.ID,
	); err != nil {
		return model.RedPacket{}, 0, err
	}

	return packet, grabPoints, nil
}

func isRetryableRedPacketGrabError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, storage.ErrConcurrentRedPacketGrabRetry) {
		return true
	}

	errText := strings.ToLower(err.Error())
	return strings.Contains(errText, "database is locked") ||
		strings.Contains(errText, "database table is locked") ||
		strings.Contains(errText, "sqlite_busy")
}

func redPacketGrabRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}

	delay := time.Duration(attempt*15) * time.Millisecond
	if nBig, err := rand.Int(rand.Reader, big.NewInt(20)); err == nil {
		delay += time.Duration(nBig.Int64()) * time.Millisecond
	}
	return delay
}

func userAlreadyGrabbedAllActiveRedPackets(userID int64, prefix string) (bool, error) {
	if storage.DB == nil || userID == 0 {
		return false, nil
	}

	activeQuery := applyRedPacketClaimScopeFilter(storage.DB.Model(&model.RedPacket{}).
		Where("left_count > ? AND is_finished = ? AND id LIKE ?", 0, false, prefix+"%").
		Where("created_at > ?", time.Now().Add(-storage.RedPacketLifetime)), userID)

	var activeCount int64
	if err := activeQuery.Count(&activeCount).Error; err != nil {
		return false, err
	}
	if activeCount == 0 {
		return false, nil
	}

	var eligibleCount int64
	eligibleQuery := applyRedPacketClaimScopeFilter(storage.DB.Model(&model.RedPacket{}).
		Where("left_count > ? AND is_finished = ? AND id LIKE ?", 0, false, prefix+"%").
		Where("created_at > ?", time.Now().Add(-storage.RedPacketLifetime)).
		Where("id NOT IN (?)", storage.DB.Model(&model.RedPacketGrab{}).
			Select("packet_id").
			Where("user_id = ?", userID)), userID)
	if err := eligibleQuery.Count(&eligibleCount).Error; err != nil {
		return false, err
	}
	return eligibleCount == 0, nil
}

func HandleGrabRedPacket(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	if msg == nil || msg.Chat == nil || msg.From == nil {
		return
	}
	if !msg.Chat.IsGroup() && !msg.Chat.IsSuperGroup() {
		telegram.ReplyText(bot, msg.Chat.ID, "请到群里发送「抢」或「沾仙气」领取红包。")
		return
	}
	if config.AppConfig.NoticeGroupID != 0 && !telegram.IsMessageFromNoticeGroup(msg) && !telegram.IsUserInGroupFresh(bot, msg.From.ID, config.AppConfig.NoticeGroupID) {
		if msg.Chat.IsPrivate() {
			telegram.ReplyText(bot, msg.Chat.ID, "⚠️ <b>访问受限：您尚未加入官方群组！</b>\n👉 请先加群后再参与抢红包。")
		}
		return
	}

	// 🚨 彻底拆除全局排队大锁 grabMutex，全面释放并发吞吐率

	userID := msg.From.ID
	chatID := msg.Chat.ID
	userName := msg.From.UserName
	if userName == "" {
		userName = msg.From.FirstName
	}
	snapshotName := textfmt.EscapeMarkdown(userName)
	displayName := textfmt.GetTelegramDisplayName(msg.From)

	var u model.User
	if walletUser, _, err := storage.EnsureUserWallet(msg.From); err != nil {
		log.Printf("❌ 创建幽灵钱包失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		safeName := textfmt.TelegramNameHTML(userID, (model.User{TelegramID: userID, DisplayName: displayName}).GroupDisplayLabel())
		telegram.ReplyHTML(bot, chatID, fmt.Sprintf("❌ %s 钱包初始化失败，请稍后重试。", safeName))
		return
	} else {
		u = walletUser
	}
	profile := u
	profile.DisplayName = displayName
	safeName := textfmt.TelegramNameHTML(userID, profile.GroupDisplayLabel())

	prefix := "HB-"
	actionWord := "抢到"
	if msg.Text == "沾仙气" {
		prefix = "FS-"
		actionWord = "沾到"
	}

	var grabPoints int
	var packet model.RedPacket

	// 🛡️ 采用乐观锁 CAS + 唯一索引双保险，杜绝重复领取。
	result, err := executeRedPacketGrabWithRetry(userID, snapshotName, prefix)
	if err == nil {
		packet = result.Packet
		grabPoints = result.Points
	}

	if err != nil {
		alreadyGrabbedAll := false
		ineligibleWorldBossPacket := false
		var redPacketStateErr error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			alreadyGrabbedAll, redPacketStateErr = userAlreadyGrabbedAllActiveRedPackets(userID, prefix)
			if redPacketStateErr == nil && !alreadyGrabbedAll {
				ineligibleWorldBossPacket, redPacketStateErr = hasActiveIneligibleWorldBossRedPacket(userID, prefix)
			}
		}
		if redPacketStateErr != nil {
			log.Printf("⚠️ 红包领取状态读取失败: user=%d prefix=%s err=%s", userID, textfmt.FormatPlainValue(prefix), textfmt.FormatPlainError(redPacketStateErr))
			telegram.ReplyHTML(bot, chatID, fmt.Sprintf("⚠️ %s 红包状态暂时读取失败，请稍后再试。", safeName))
		} else if errors.Is(err, storage.ErrAlreadyGrabbed) || (errors.Is(err, gorm.ErrRecordNotFound) && alreadyGrabbedAll) {
			if prefix == "FS-" {
				telegram.ReplyHTML(bot, chatID, fmt.Sprintf("✋ %s 您已经在这场机缘中沾过仙气了，不可多贪！", safeName))
			} else {
				telegram.ReplyHTML(bot, chatID, fmt.Sprintf("✋ %s 你已经抢过这个红包啦！", safeName))
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) && ineligibleWorldBossPacket {
			telegram.ReplyHTML(bot, chatID, fmt.Sprintf("⚔️ %s 这份 Boss 红包仅限本期最终伤害达标（≥3）的有效参与道友领取。", safeName))
		} else if errors.Is(err, storage.ErrConcurrentRedPacketGrabRetry) {
			log.Printf("⚠️ 红包领取并发重试耗尽: user=%d prefix=%s err=%s", userID, textfmt.FormatPlainValue(prefix), textfmt.FormatPlainError(err))
			if prefix == "FS-" {
				telegram.ReplyHTML(bot, chatID, "⏳ 当前仙缘争抢太激烈，请再发送 <code>沾仙气</code> 试一次。")
			} else {
				telegram.ReplyHTML(bot, chatID, "⏳ 当前红包争抢太激烈，请再抢一次。")
			}
		} else {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				log.Printf("⚠️ 红包领取失败: user=%d prefix=%s err=%s", userID, textfmt.FormatPlainValue(prefix), textfmt.FormatPlainError(err))
			}
			if prefix == "FS-" {
				telegram.ReplyHTML(bot, chatID, "🫙 哎呀手慢了，当前天地福泽已被瓜分完毕，静待下一位大能飞升吧！")
			} else {
				telegram.ReplyHTML(bot, chatID, "🫙 哎呀手慢了，当前没有正在发放的红包，或者已经被抢光啦！")
			}
		}
		return
	}

	var balanceText string
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		log.Printf("⚠️ 红包领取后余额读取失败: user=%d packet=%s err=%s", userID, textfmt.FormatPlainValue(packet.ID), textfmt.FormatPlainError(err))
		balanceText = "<code>读取失败</code>"
	} else {
		balanceText = fmt.Sprintf("<code>%d</code> 积分", u.Points)
	}
	if packet.LeftCount == 0 {
		var grabs []model.RedPacketGrab
		grabsErr := storage.DB.Where("packet_id = ?", packet.ID).Order("points desc").Find(&grabs).Error
		if grabsErr != nil {
			log.Printf("⚠️ 红包抢空榜读取失败: packet=%s user=%d err=%s", textfmt.FormatPlainValue(packet.ID), userID, textfmt.FormatPlainError(grabsErr))
		}

		var title, senderTitle string
		if prefix == "FS-" {
			title = "💥 <b>本次天地福泽已被大家吸收完毕！</b>"
			senderTitle = "天道赐福"
		} else {
			title = "💥 <b>该红包已被抢空！</b>"
			senderTitle = "发起人"
		}

		senderName := textfmt.TelegramNameHTML(packet.SenderID, storage.GroupNameIn(storage.DB, packet.SenderID, textfmt.UnescapeMarkdown(packet.SenderName)))
		summary := fmt.Sprintf("\n\n%s\n\n🧧 %s: %s\n💰 总积分: %d\n📦 总份数: %d\n\n<b>📊 气运争夺风云榜：</b>\n", title, senderTitle, senderName, packet.TotalPoints, packet.Count)
		names := storage.LoadGroupNames(storage.DB, grabs, func(grab model.RedPacketGrab) int64 { return grab.UserID })
		grabLabel := func(grab model.RedPacketGrab) string {
			return textfmt.TelegramNameHTML(grab.UserID, names.Or(grab.UserID, textfmt.UnescapeMarkdown(grab.GrabberName)))
		}
		bestPoints, bestUser := 0, ""
		if grabsErr != nil {
			summary += "\n⚠️ 气运榜暂时读取失败，请稍后查看。\n"
		} else if len(grabs) > 0 {
			bestPoints, bestUser = grabs[0].Points, grabLabel(grabs[0])
		}
		for i, g := range grabs {
			medal := "▪️"
			if i == 0 {
				medal = "🥇"
			} else if i == 1 {
				medal = "🥈"
			} else if i == 2 {
				medal = "🥉"
			}
			summary += fmt.Sprintf("%s %s : <code>%d</code> 积分\n", medal, grabLabel(g), g.Points)
		}
		if bestUser != "" {
			summary += fmt.Sprintf("\n👑 <b>手气最佳</b> 👑\n🏆 恭喜 %s 狂揽 <code>%d</code> 积分！", bestUser, bestPoints)
		}

		for _, part := range splitRedPacketNoticeLines(fmt.Sprintf("🎉 恭喜 %s %s了最后一份 <b>%d</b> 积分！\n🪙 当前总资产: %s%s", safeName, actionWord, grabPoints, balanceText, summary)) {
			telegram.ReplyHTML(bot, chatID, part)
		}
	} else {
		telegram.ReplyHTML(bot, chatID, fmt.Sprintf("🎉 恭喜 %s %s了 <b>%d</b> 积分！\n🪙 当前总资产: %s\n\n📦 剩余份数: <code>%d</code> 份", safeName, actionWord, grabPoints, balanceText, packet.LeftCount))
	}
}

func splitRedPacketNoticeLines(message string) []string {
	const limit = 3800
	parts := make([]string, 0, 2)
	var current strings.Builder
	currentUnits := 0
	for _, line := range strings.SplitAfter(message, "\n") {
		lineUnits := len(utf16.Encode([]rune(line)))
		if currentUnits > 0 && currentUnits+lineUnits > limit {
			parts = append(parts, current.String())
			current.Reset()
			currentUnits = 0
		}
		if lineUnits > limit {
			// Names supplied by Telegram are shorter than one message. This
			// fallback also keeps an oversized database value deliverable.
			parts = append(parts, telegram.SplitMessageText(line)...)
			continue
		}
		current.WriteString(line)
		currentUnits += lineUnits
	}
	if currentUnits > 0 {
		parts = append(parts, current.String())
	}
	return parts
}

func BackupDatabaseToTelegram(bot *tgbotapi.BotAPI, actorID int64, reason string) {
	messageID, err := telegram.SendEncryptedBackupToTelegram(bot, "manual")
	if err != nil {
		log.Printf("⚠️ 手动加密备份失败: actor=%d err=%s", actorID, textfmt.FormatPlainError(err))
		auditErr := storage.WriteAuditLogInTx(storage.DB, actorID, "MANUAL_BACKUP_FAILED", "database_backup", 0, fmt.Sprintf("手动触发加密数据库备份失败，原因：%s，错误：%s", textfmt.FormatPlainValue(reason), textfmt.FormatPlainError(err)))
		if auditErr != nil {
			log.Printf("⚠️ 手动加密备份失败审计写入失败: actor=%d err=%s", actorID, textfmt.FormatPlainError(auditErr))
			telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 手动加密备份失败，且失败审计写入失败。\n\n备份错误: %s\n审计错误: %s", textfmt.FormatPlainError(err), textfmt.FormatPlainError(auditErr)))
		}
		telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 手动加密备份失败\n\n错误: %s", textfmt.FormatPlainError(err)))
		return
	}

	if auditErr := storage.WriteAuditLogInTx(storage.DB, actorID, "MANUAL_BACKUP", "database_backup", 0, fmt.Sprintf("手动触发加密数据库备份成功，message_id=%d，原因：%s", messageID, textfmt.FormatPlainValue(reason))); auditErr != nil {
		log.Printf("⚠️ 手动加密备份成功审计写入失败: actor=%d message_id=%d err=%s", actorID, messageID, textfmt.FormatPlainError(auditErr))
		telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 手动加密备份已发送，但成功审计写入失败，请人工核查。\n\nmessage_id: %d\n审计错误: %s", messageID, textfmt.FormatPlainError(auditErr)))
	}
	log.Printf("✅ 手动加密备份发送成功: actor=%d message_id=%d", actorID, messageID)
}
