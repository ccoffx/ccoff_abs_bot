package game

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func remindSectLotteryMembers(bot *tgbotapi.BotAPI, lotteryID uint) (int, int) {
	var lot model.SectLottery
	if err := storage.DB.Where("id = ?", lotteryID).First(&lot).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖提醒活动失败: lottery=%d err=%s", lotteryID, textfmt.FormatPlainError(err))
		return 0, 0
	}
	if lot.Status != sectLotteryStatusActive {
		return 0, 0
	}

	var members []model.SectMember
	if err := storage.DB.Where("sect_id = ?", lot.SectID).Order("joined_at asc, id asc").Find(&members).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖提醒成员失败: lottery=%d sect=%d err=%s", lotteryID, lot.SectID, textfmt.FormatPlainError(err))
		return 0, 0
	}

	delivered := 0
	failed := 0
	for _, member := range members {
		alreadyDelivered, err := sectLotteryReminderAlreadyDelivered(lotteryID, member.UserID)
		if err != nil {
			log.Printf("⚠️ 查询宗门抽奖提醒去重状态失败，跳过本次投递: lottery=%d user=%d err=%s", lotteryID, member.UserID, textfmt.FormatPlainError(err))
			failed++
			continue
		}
		if alreadyDelivered {
			continue
		}
		if deliverSectLotteryReminder(bot, lot, member) {
			delivered++
		} else {
			failed++
		}
	}
	return delivered, failed
}

func sectLotteryReminderAlreadyDelivered(lotteryID uint, userID int64) (bool, error) {
	var count int64
	if err := storage.DB.Model(&model.SectLotteryReminder{}).
		Where("lottery_id = ? AND user_id = ? AND status = ?", lotteryID, userID, sectLotteryReminderDelivered).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func deliverSectLotteryReminder(bot *tgbotapi.BotAPI, lot model.SectLottery, member model.SectMember) bool {
	text := sectLotteryReminderText(lot)
	if err := sendNoAutoDeletePlainText(bot, member.UserID, text); err != nil {
		if markErr := markSectLotteryReminder(lot, member, sectLotteryReminderFailed, textfmt.FormatTelegramSendError(err)); markErr != nil {
			log.Printf("⚠️ 记录宗门抽奖提醒失败状态失败: lottery=%d user=%d err=%s", lot.ID, member.UserID, textfmt.FormatPlainError(markErr))
		}
		return false
	}
	if err := markSectLotteryReminder(lot, member, sectLotteryReminderDelivered, ""); err != nil {
		log.Printf("⚠️ 记录宗门抽奖提醒成功状态失败，后续可能重复补发: lottery=%d user=%d err=%s", lot.ID, member.UserID, textfmt.FormatPlainError(err))
		return false
	}
	return true
}

func markSectLotteryReminder(lot model.SectLottery, member model.SectMember, status string, reason string) error {
	reason = textfmt.FormatPlainValue(reason)
	now := time.Now()
	reminder := model.SectLotteryReminder{
		LotteryID: lot.ID,
		SectID:    lot.SectID,
		UserID:    member.UserID,
		UserName:  member.UserName,
		Status:    status,
		LastError: reason,
	}
	if status == sectLotteryReminderDelivered {
		reminder.SentAt = &now
	}
	reminder.UpdatedAt = now
	return upsertSectLotteryReminderRecord(storage.DB, &reminder)
}

func sectLotteryReminderText(lot model.SectLottery) string {
	rule := ""
	if lot.Mode == sectLotteryModeCount {
		rule = fmt.Sprintf("满 %d 人开奖", lot.TargetEntryCount)
	} else if lot.DrawAt != nil {
		rule = "定时开奖：" + lot.DrawAt.Format("2006-01-02 15:04")
	} else {
		rule = "定时开奖"
	}
	return fmt.Sprintf("🎁 宗门福利抽奖已开启\n\n宗门：%s\n活动：%s\n活动ID：%d\n规则：%s\n奖品数量：%d\n参与门槛：历史贡献 >= %d\n\n如需参与，请私聊发送：\n"+textfmt.Copyable("参加宗门抽奖 %d"), textfmt.LotteryDisplayText(lot.SectName, 80, "-"), textfmt.LotteryDisplayText(lot.Title, 80, "-"), lot.ID, rule, lot.PrizeCount, sectLotteryMinContribution, lot.ID)
}

func loadSectLotteryForOperator(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawID string) (model.SectLottery, bool) {
	var zero model.SectLottery
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "宗门抽奖请私聊 Bot 查看和管理。")
		return zero, false
	}
	id, err := strconv.ParseUint(strings.TrimSpace(rawID), 10, 64)
	if err != nil || id == 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable("查看宗门抽奖 活动ID"))
		return zero, false
	}
	member, _, err := sectLotteryCreatorContext(msg.From.ID)
	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, sectLotteryActionErrorText(err))
		return zero, false
	}
	if !canUpgradeSectAsset(member.Role) {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 只有宗主或长老可以查看或管理宗门抽奖。")
		return zero, false
	}
	var lot model.SectLottery
	if err := storage.DB.Where("id = ? AND sect_id = ?", uint(id), member.SectID).First(&lot).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 宗门抽奖不存在。")
		} else {
			log.Printf("⚠️ 宗门抽奖详情读取失败: lottery=%d sect=%d user=%d err=%s", id, member.SectID, msg.From.ID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 宗门抽奖读取失败，请稍后重试。")
		}
		return zero, false
	}
	return lot, true
}

func notifySectLotteryCreatorSummary(bot *tgbotapi.BotAPI, creatorID int64, lot model.SectLottery, delivered int, failed int, unassigned int) {
	if creatorID == 0 {
		return
	}
	var winners []model.SectLotteryWinner
	winnersErr := storage.DB.Where("lottery_id = ?", lot.ID).Order("id asc").Find(&winners).Error
	if err := winnersErr; err != nil {
		log.Printf("⚠️ 查询宗门抽奖创建者摘要中奖名单失败: lottery=%d creator=%d err=%s", lot.ID, creatorID, textfmt.FormatPlainError(err))
	}
	text := sectLotteryCreatorSummaryText(lot, winners, delivered, failed, unassigned, winnersErr)
	for _, part := range telegram.SplitMessageText(text) {
		if err := sendNoAutoDeletePlainText(bot, creatorID, part); err != nil {
			log.Printf("⚠️ 宗门抽奖创建者摘要发送失败: lottery=%d creator=%d err=%s", lot.ID, creatorID, textfmt.FormatTelegramSendError(err))
			return
		}
	}
}

func sectLotteryCreatorSummaryText(lot model.SectLottery, winners []model.SectLotteryWinner, delivered int, failed int, unassigned int, winnersErr error) string {
	var b strings.Builder
	b.WriteString("✅ 宗门抽奖已开奖\n\n")
	b.WriteString(fmt.Sprintf("活动：%s\n参与人数：%d\n奖品数量：%d\n成功发送：%d\n发送失败：%d\n未分配卡密：%d", textfmt.LotteryDisplayText(lot.Title, 80, "-"), lot.EntryCount, lot.PrizeCount, delivered, failed, unassigned))
	if winnersErr != nil {
		b.WriteString(fmt.Sprintf("\n\n中奖名单读取失败，请稍后发送「查看宗门抽奖 %d」查看。", lot.ID))
		return b.String()
	}
	if len(winners) == 0 {
		b.WriteString("\n\n中奖名单：无")
		return b.String()
	}
	b.WriteString("\n\n中奖名单：\n")
	names := storage.LoadGroupNames(storage.DB, winners, func(winner model.SectLotteryWinner) int64 { return winner.UserID })
	for i, winner := range winners {
		name := textfmt.TelegramNameMention(winner.UserID, names.Or(winner.UserID, winner.UserName), 40)
		b.WriteString(fmt.Sprintf("%d. %s（TG ID：%d） - %s\n", i+1, name, winner.UserID, sectLotteryWinnerStatusText(winner.Status)))
	}
	b.WriteString("\n卡密已仅私聊发送给中奖者，摘要不展示卡密明文。")
	return strings.TrimSpace(b.String())
}

func sectLotteryCreatorContext(userID int64) (model.SectMember, model.Sect, error) {
	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return member, model.Sect{}, err
		}
		return member, model.Sect{}, storage.ErrNotInSect
	}
	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		return member, sect, err
	}
	return member, sect, nil
}

func validateSectLotteryUserEligibleTx(tx *gorm.DB, member model.SectMember) error {
	var u model.User
	if err := tx.Where("telegram_id = ?", member.UserID).First(&u).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		return storage.ErrUserNotFound
	}
	now := time.Now()
	if !sectLotteryUserEligibleAt(u, now) {
		return storage.ErrSectLotteryUserIneligible
	}
	usable, err := storage.UserHasUsableLocalAbsAccountTxAt(tx, u, now)
	if err != nil {
		return err
	}
	if !usable {
		return storage.ErrSectLotteryUserIneligible
	}
	return nil
}

func sectLotteryUserEligibleAt(u model.User, now time.Time) bool {
	if u.IsSuspended || u.AdminSuspended || (!u.IsWhitelist && storage.IsUserExpiredAt(u, now)) || u.Status != "active" {
		return false
	}
	return storage.IsFormalAccount(u)
}

func sectLotteryEntryStillEligibleTx(tx *gorm.DB, sectID int64, userID int64) (bool, error) {
	var member model.SectMember
	if err := tx.Where("sect_id = ? AND user_id = ?", sectID, userID).First(&member).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return false, err
		}
		return false, nil
	}
	if err := validateSectLotteryUserEligibleTx(tx, member); err != nil {
		if errors.Is(err, storage.ErrUserNotFound) || errors.Is(err, storage.ErrSectLotteryUserIneligible) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func normalizeSectLotteryTitle(title string) (string, bool) {
	title = strings.TrimSpace(title)
	if len([]rune(title)) < sectLotteryTitleMinRunes || len([]rune(title)) > sectLotteryTitleMaxRunes {
		return "", false
	}
	for _, r := range title {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	if textfmt.ContainsDisallowedControl(title, false) {
		return "", false
	}
	return title, true
}

func parseSectLotterySecrets(text string) ([]string, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	seen := make(map[string]bool)
	for _, line := range lines {
		secret := strings.TrimSpace(line)
		if secret == "" {
			continue
		}
		if len([]rune(secret)) > sectLotterySecretMaxLen || textfmt.ContainsDisallowedControl(secret, false) {
			return nil, fmt.Errorf("卡密不能超过 %d 字，且不能包含控制字符", sectLotterySecretMaxLen)
		}
		if seen[secret] {
			return nil, fmt.Errorf("存在重复卡密：%s", security.MaskSecret(secret))
		}
		seen[secret] = true
		out = append(out, secret)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("未识别到有效卡密")
	}
	if len(out) > sectLotteryMaxSecrets {
		return nil, fmt.Errorf("单次最多导入 %d 条卡密", sectLotteryMaxSecrets)
	}
	return out, nil
}

func formatSectLotteryCreateConfirm(session *telegram.SessionState, prizeCount int) string {
	mode := session.GetTemp("sect_lottery_mode")
	rule := ""
	if mode == sectLotteryModeCount {
		rule = fmt.Sprintf("满 %s 人开奖", session.GetTemp("sect_lottery_limit"))
	} else {
		rule = session.GetTemp("sect_lottery_draw_desc")
	}
	return fmt.Sprintf("请确认创建宗门抽奖：\n\n宗门：%s\n活动：%s\n开奖：%s\n奖品数量：%d\n参与门槛：历史贡献 >= %d\n\n确认创建请回复："+textfmt.Copyable("%s")+"\n取消请回复："+textfmt.Copyable("取消"), session.GetTemp("sect_lottery_sect_name"), session.GetTemp("sect_lottery_title"), rule, prizeCount, sectLotteryMinContribution, sectLotteryCreateConfirmCommand)
}

func sectLotteryActionErrorText(err error) string {
	switch {
	case errors.Is(err, storage.ErrNotInSect):
		return "❌ 您当前没有加入宗门。"
	case errors.Is(err, storage.ErrSectNoPermission):
		return "❌ 权限不足。"
	case errors.Is(err, storage.ErrLotteryNotActive):
		return "❌ 该宗门抽奖不存在或已结束。"
	case errors.Is(err, storage.ErrLotteryWaitingDraw):
		return "⏳ 该宗门抽奖已到开奖时间，正在等待系统开奖。"
	case errors.Is(err, storage.ErrLotteryAlreadyJoined):
		return "✅ 你当前已经参与过该宗门抽奖，请发送「宗门抽奖」查看活动列表。"
	case errors.Is(err, storage.ErrSectLotteryContributionTooLow):
		return fmt.Sprintf("❌ 宗门历史贡献需达到 %d 才可参与。", sectLotteryMinContribution)
	case errors.Is(err, storage.ErrSectLotteryUserIneligible):
		return "❌ 当前账号状态不可参与宗门抽奖。"
	default:
		return "❌ 操作失败：" + textfmt.FormatPlainError(err)
	}
}

func sectLotteryStatusText(status string) string {
	switch status {
	case sectLotteryStatusActive:
		return "可参与"
	case sectLotteryStatusDrawing:
		return "开奖中"
	case sectLotteryStatusDrawn:
		return "已开奖"
	case sectLotteryStatusCancelled:
		return "已取消"
	default:
		return "未知"
	}
}

func sectLotteryWinnerStatusText(status string) string {
	switch status {
	case sectLotteryWinnerAssigned:
		return "待发送"
	case sectLotteryWinnerDelivered:
		return "已发送"
	case sectLotteryWinnerFailed:
		return "发送失败"
	default:
		return "未知"
	}
}

func sendNoAutoDeletePlainText(bot *tgbotapi.BotAPI, chatID int64, text string) error {
	msg := tgbotapi.NewMessage(chatID, text)
	_, err := telegram.SendNoAutoDelete(bot, msg)
	return err
}

func encryptSectLotterySecret(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("EMPTY_SECT_LOTTERY_SECRET")
	}
	pepper := security.GetSensitivePepper()
	if pepper == "" {
		return "", storage.ErrSecurityPepperNotConfigured
	}
	key := sha256.Sum256([]byte("sect-lottery-secret:" + pepper))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, []byte(raw), nil)
	payload := append(nonce, sealed...)
	return "gcm$" + base64.RawURLEncoding.EncodeToString(payload), nil
}

func decryptSectLotterySecret(encrypted string) (string, error) {
	encrypted = strings.TrimSpace(encrypted)
	if !strings.HasPrefix(encrypted, "gcm$") {
		return "", fmt.Errorf("INVALID_SECT_LOTTERY_SECRET_CIPHER")
	}
	pepper := security.GetSensitivePepper()
	if pepper == "" {
		return "", storage.ErrSecurityPepperNotConfigured
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encrypted, "gcm$"))
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte("sect-lottery-secret:" + pepper))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(payload) <= gcm.NonceSize() {
		return "", fmt.Errorf("INVALID_SECT_LOTTERY_SECRET_PAYLOAD")
	}
	nonce := payload[:gcm.NonceSize()]
	ciphertext := payload[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func shuffleSectLotteryEntries(items []model.SectLotteryEntry) error {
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

func shuffleSectLotteryPrizes(items []model.SectLotteryPrize) error {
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

func StartSectLotteryScheduler(bot *tgbotapi.BotAPI) {
	go func() {
		runSectLotterySchedulerTick(bot)
		remindActiveSectLotteriesOnStartup(bot)
		ticker := time.NewTicker(sectLotterySchedulerInterval)
		defer ticker.Stop()
		for range ticker.C {
			runSectLotterySchedulerTick(bot)
		}
	}()
	log.Println("✅ 宗门抽奖定时开奖调度器已启动。")
}

func remindActiveSectLotteriesOnStartup(bot *tgbotapi.BotAPI) {
	var lots []model.SectLottery
	if err := storage.DB.Where("status = ?", sectLotteryStatusActive).
		Order("created_at asc").
		Limit(sectLotteryMaxScheduledDraws).
		Find(&lots).Error; err != nil {
		log.Printf("⚠️ 查询待补发提醒宗门抽奖失败: %s", textfmt.FormatPlainError(err))
		return
	}
	for _, lot := range lots {
		success, failed := remindSectLotteryMembers(bot, lot.ID)
		if success > 0 || failed > 0 {
			log.Printf("✅ 宗门抽奖启动补发提醒完成: lottery=%d success=%d failed=%d", lot.ID, success, failed)
		}
	}
}

func runSectLotterySchedulerTick(bot *tgbotapi.BotAPI) {
	now := time.Now()
	var lots []model.SectLottery
	if err := storage.DB.Where("status = ? AND ((mode = ? AND draw_at IS NOT NULL AND draw_at <= ?) OR (mode = ? AND target_entry_count > 0 AND entry_count >= target_entry_count))", sectLotteryStatusActive, sectLotteryModeTime, now, sectLotteryModeCount).
		Order("created_at asc, id asc").
		Limit(sectLotteryMaxScheduledDraws).
		Find(&lots).Error; err != nil {
		log.Printf("⚠️ 查询到期宗门抽奖失败: %s", textfmt.FormatPlainError(err))
		return
	}
	for _, lot := range lots {
		if err := drawSectLottery(bot, lot.ID, "scheduled"); err != nil && !errors.Is(err, storage.ErrLotteryNotActive) {
			log.Printf("⚠️ 定时宗门抽奖开奖失败: lottery=%d err=%s", lot.ID, textfmt.FormatPlainError(err))
			telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 宗门抽奖 #%d 定时开奖失败：%s", lot.ID, textfmt.FormatPlainError(err)))
		}
	}
}
