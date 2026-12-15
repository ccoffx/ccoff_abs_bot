package activity

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func getLotteryPrizeDisplayNameInTx(tx *gorm.DB, activityID uint, winner model.LotteryWinner) (string, error) {
	if tx == nil {
		return "", fmt.Errorf("DB_TX_EMPTY")
	}
	if activityID == 0 || winner.PrizeID == 0 {
		return "", fmt.Errorf("PRIZE_ID_EMPTY")
	}

	var prize model.LotteryPrize
	if err := tx.Select("id", "activity_id", "prize_type", "display_name").
		Where("id = ? AND activity_id = ? AND deleted_at IS NULL", winner.PrizeID, activityID).
		First(&prize).Error; err != nil {
		return "", err
	}
	if !lotteryPrizeMatchesWinner(prize, activityID, winner) {
		return "", fmt.Errorf("LOTTERY_PRIZE_MISMATCH")
	}

	itemName := strings.TrimSpace(prize.DisplayName)
	if itemName == "" {
		return "", fmt.Errorf("PRIZE_DISPLAY_EMPTY")
	}
	return itemName, nil
}

func getLotteryPrizeInTx(tx *gorm.DB, activityID uint, winner model.LotteryWinner) (model.LotteryPrize, error) {
	if tx == nil {
		return model.LotteryPrize{}, fmt.Errorf("DB_TX_EMPTY")
	}
	if activityID == 0 || winner.PrizeID == 0 {
		return model.LotteryPrize{}, fmt.Errorf("PRIZE_ID_EMPTY")
	}

	var prize model.LotteryPrize
	if err := tx.Where("id = ? AND activity_id = ? AND deleted_at IS NULL", winner.PrizeID, activityID).
		First(&prize).Error; err != nil {
		return model.LotteryPrize{}, err
	}
	if !lotteryPrizeMatchesWinner(prize, activityID, winner) {
		return model.LotteryPrize{}, fmt.Errorf("LOTTERY_PRIZE_MISMATCH")
	}
	return prize, nil
}

func lotteryPrizeMatchesWinner(prize model.LotteryPrize, activityID uint, winner model.LotteryWinner) bool {
	return activityID != 0 &&
		prize.ID == winner.PrizeID &&
		prize.ActivityID == activityID &&
		strings.TrimSpace(prize.PrizeType) == strings.TrimSpace(winner.PrizeType)
}

func grantLotteryInventoryItemInTx(tx *gorm.DB, userID int64, itemName string, quantity int) error {
	if tx == nil {
		return fmt.Errorf("DB_TX_EMPTY")
	}
	itemName = strings.TrimSpace(itemName)
	if userID == 0 || itemName == "" || quantity <= 0 {
		return fmt.Errorf("INVALID_INVENTORY_GRANT")
	}

	res := tx.Clauses(game.InventoryQuantityUpsertClause(quantity)).Create(&model.Inventory{
		UserID:   userID,
		ItemName: itemName,
		Quantity: quantity,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("LOTTERY_INVENTORY_GRANT_MISSED")
	}
	return nil
}

func sendLotteryPlainText(bot *tgbotapi.BotAPI, chatID int64, text string) error {
	msg := tgbotapi.NewMessage(chatID, text)
	_, err := telegram.SendAutoDelete(bot, msg)
	return err
}

func sendLotteryReplyPlainText(bot *tgbotapi.BotAPI, sourceMsg *tgbotapi.Message, text string) {
	if bot == nil || sourceMsg == nil || sourceMsg.Chat == nil {
		return
	}

	msg := tgbotapi.NewMessage(sourceMsg.Chat.ID, text)
	msg.ReplyToMessageID = sourceMsg.MessageID
	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("⚠️ 抽奖回复消息发送失败: chat=%d message=%d err=%s", sourceMsg.Chat.ID, sourceMsg.MessageID, textfmt.FormatTelegramSendError(err))
		telegram.SendPlainText(bot, sourceMsg.Chat.ID, text)
	}
}

func pinLotteryMessage(bot *tgbotapi.BotAPI, chatID int64, messageID int, activityID uint, label string) bool {
	if bot == nil || chatID == 0 || messageID == 0 {
		return false
	}

	cfg := tgbotapi.PinChatMessageConfig{
		ChatID:              chatID,
		MessageID:           messageID,
		DisableNotification: true,
	}
	if _, err := bot.Request(cfg); err != nil {
		safeLabel := textfmt.FormatPlainValue(label)
		log.Printf("⚠️ 抽奖消息置顶失败: activity=%d label=%s chat=%d message=%d err=%s", activityID, safeLabel, chatID, messageID, textfmt.FormatTelegramSendError(err))
		telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 抽奖 #%d 的%s消息发送成功，但置顶失败。请检查 Bot 是否有群置顶权限。\n\nchat=%d message=%d err=%s", activityID, safeLabel, chatID, messageID, textfmt.FormatPlainError(err)))
		return false
	}
	return true
}

func unpinLotteryMessage(bot *tgbotapi.BotAPI, chatID int64, messageID int, activityID uint, label string) bool {
	if bot == nil || chatID == 0 || messageID == 0 {
		return false
	}

	cfg := tgbotapi.UnpinChatMessageConfig{
		ChatID:    chatID,
		MessageID: messageID,
	}
	if _, err := bot.Request(cfg); err != nil {
		if lotteryUnpinAlreadyDone(err) {
			return true
		}
		safeLabel := textfmt.FormatPlainValue(label)
		log.Printf("⚠️ 抽奖消息取消置顶失败: activity=%d label=%s chat=%d message=%d err=%s", activityID, safeLabel, chatID, messageID, textfmt.FormatTelegramSendError(err))
		telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 抽奖 #%d 的%s消息取消置顶失败，请人工检查。\n\nchat=%d message=%d err=%s", activityID, safeLabel, chatID, messageID, textfmt.FormatPlainError(err)))
		return false
	}
	return true
}

func lotteryUnpinAlreadyDone(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "message to unpin not found") ||
		strings.Contains(message, "message not found") ||
		strings.Contains(message, "message is not pinned")
}

func encryptLotteryCustomCode(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !validLotteryCustomCode(raw) {
		return "", fmt.Errorf("INVALID_LOTTERY_CUSTOM_CODE")
	}

	pepper := security.GetSensitivePepper()
	if pepper == "" {
		return "", storage.ErrSecurityPepperNotConfigured
	}

	key := sha256.Sum256([]byte("lottery-custom-code:" + pepper))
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
	return "gcm$" + base64.RawURLEncoding.EncodeToString(append(nonce, sealed...)), nil
}

func decryptLotteryCustomCode(encrypted string) (string, error) {
	encrypted = strings.TrimSpace(encrypted)
	if !strings.HasPrefix(encrypted, "gcm$") {
		return "", fmt.Errorf("INVALID_LOTTERY_CUSTOM_CODE_CIPHER")
	}

	pepper := security.GetSensitivePepper()
	if pepper == "" {
		return "", storage.ErrSecurityPepperNotConfigured
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encrypted, "gcm$"))
	if err != nil {
		return "", err
	}

	key := sha256.Sum256([]byte("lottery-custom-code:" + pepper))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(payload) <= gcm.NonceSize() {
		return "", fmt.Errorf("INVALID_LOTTERY_CUSTOM_CODE_PAYLOAD")
	}

	plain, err := gcm.Open(nil, payload[:gcm.NonceSize()], payload[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	code := string(plain)
	if !validLotteryCustomCode(code) {
		return "", fmt.Errorf("INVALID_LOTTERY_CUSTOM_CODE_PLAIN")
	}
	return code, nil
}

func lotteryWinnerShouldExpire(activity model.LotteryActivity, winner model.LotteryWinner, now time.Time) bool {
	return winner.Status == lotteryWinnerPending &&
		activity.ClaimDeadlineAt != nil &&
		!now.Before(*activity.ClaimDeadlineAt)
}

func createLotteryInviteCodeInTx(tx *gorm.DB) (string, error) {
	for i := 0; i < 5; i++ {
		code := "YQM-" + security.GenerateRandomCode(12)
		if err := storage.CreateInviteCodeRecord(tx, code); err == nil {
			return code, nil
		} else if !storage.IsUniqueConstraintError(err) {
			return "", err
		}
	}
	return "", storage.ErrCreateInviteCodeFailed
}

func createLotteryWhitelistCodeInTx(tx *gorm.DB, createdByID int64) (string, error) {
	for i := 0; i < 5; i++ {
		code := "WL-" + security.GenerateRandomCode(32)
		hash := security.HashSensitiveToken(code)
		if hash == "" {
			return "", storage.ErrSecurityPepperNotConfigured
		}
		record := model.WhitelistCode{CodeHash: hash, CodePreview: security.MaskSecret(code), CreatedByID: createdByID}
		res := tx.Create(&record)
		if res.Error != nil {
			if storage.IsUniqueConstraintError(res.Error) {
				continue
			}
			return "", res.Error
		}
		if res.RowsAffected != 1 {
			return "", fmt.Errorf("LOTTERY_WHITELIST_CODE_CREATE_MISSED")
		}
		return code, nil
	}
	return "", fmt.Errorf("LOTTERY_WHITELIST_CODE_COLLISION_LIMIT")
}

func createLotteryRenewCodeInTx(tx *gorm.DB, days int) (string, error) {
	for i := 0; i < 5; i++ {
		code := fmt.Sprintf("R%d-%s", days, security.GenerateRandomCode(16))
		if err := storage.CreateRenewCodeRecord(tx, code, days); err == nil {
			return code, nil
		} else if !storage.IsUniqueConstraintError(err) {
			return "", err
		}
	}
	return "", storage.ErrCreateRenewCodeFailed
}

func expireLotteryWinnerInTx(tx *gorm.DB, activityID uint, winnerID uint, userID int64, detail string) (bool, error) {
	if tx == nil || activityID == 0 || winnerID == 0 || userID == 0 {
		return false, fmt.Errorf("LOTTERY_EXPIRE_INVALID")
	}
	detail = strings.TrimSpace(detail)
	if detail == "" {
		detail = "claim deadline exceeded"
	}

	res := tx.Model(&model.LotteryWinner{}).
		Where("id = ? AND activity_id = ? AND user_id = ? AND status = ?", winnerID, activityID, userID, lotteryWinnerPending).
		Update("status", lotteryWinnerExpired)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	return true, createLotteryClaimLogInTx(tx, &model.LotteryClaimLog{
		ActivityID: activityID,
		WinnerID:   winnerID,
		UserID:     userID,
		Action:     "expired",
		Detail:     detail,
	})
}
