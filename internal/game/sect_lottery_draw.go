package game

import (
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/background"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func drawSectLottery(bot *tgbotapi.BotAPI, lotteryID uint, reason string) error {
	now := time.Now()
	var lot model.SectLottery
	var creatorID int64
	var winners []model.SectLotteryWinner
	var delivered int
	var failed int
	var unassigned int

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.SectLottery{}).
			Where("id = ? AND status = ?", lotteryID, sectLotteryStatusActive).
			Update("status", sectLotteryStatusDrawing)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrLotteryNotActive
		}
		if err := tx.Where("id = ?", lotteryID).First(&lot).Error; err != nil {
			return err
		}
		creatorID = lot.CreatorID

		var entries []model.SectLotteryEntry
		if err := tx.Where("lottery_id = ?", lotteryID).Order("id asc").Find(&entries).Error; err != nil {
			return err
		}
		var prizes []model.SectLotteryPrize
		if err := tx.Where("lottery_id = ? AND status = ?", lotteryID, sectLotteryPrizePending).Order("id asc").Find(&prizes).Error; err != nil {
			return err
		}
		if len(entries) == 0 || len(prizes) == 0 {
			unassigned = len(prizes)
			lot.EntryCount = len(entries)
			lot.WinnerCount = 0
			drawRes := tx.Model(&model.SectLottery{}).Where("id = ? AND status = ?", lotteryID, sectLotteryStatusDrawing).Updates(map[string]interface{}{
				"status":       sectLotteryStatusDrawn,
				"drawn_at":     &now,
				"entry_count":  len(entries),
				"winner_count": 0,
				"result_note":  fmt.Sprintf("reason=%s entries=%d prizes=%d", textfmt.FormatPlainValue(reason), len(entries), len(prizes)),
			})
			if drawRes.Error != nil {
				return drawRes.Error
			}
			if drawRes.RowsAffected == 0 {
				return fmt.Errorf("SECT_LOTTERY_DRAW_STATE_CHANGED")
			}
			return storage.WriteAuditLogInTx(tx, 0, "DRAW_SECT_LOTTERY", fmt.Sprintf("%d", lotteryID), 0,
				fmt.Sprintf("宗门抽奖开奖 sect=%d entries=%d prizes=%d winners=0 reason=%s", lot.SectID, len(entries), len(prizes), textfmt.FormatPlainValue(reason)))
		}

		if err := shuffleSectLotteryEntries(entries); err != nil {
			return fmt.Errorf("shuffle sect lottery entries: %w", err)
		}
		if err := shuffleSectLotteryPrizes(prizes); err != nil {
			return fmt.Errorf("shuffle sect lottery prizes: %w", err)
		}
		prizeIndex := 0
		for _, entry := range entries {
			if prizeIndex >= len(prizes) {
				break
			}
			stillEligible, eligibilityErr := sectLotteryEntryStillEligibleTx(tx, lot.SectID, entry.UserID)
			if eligibilityErr != nil {
				return eligibilityErr
			}
			if !stillEligible {
				continue
			}
			prize := prizes[prizeIndex]
			winner := model.SectLotteryWinner{
				LotteryID: lotteryID,
				SectID:    lot.SectID,
				PrizeID:   prize.ID,
				UserID:    entry.UserID,
				UserName:  entry.UserName,
				Status:    sectLotteryWinnerAssigned,
			}
			created, err := createSectLotteryWinnerInTx(tx, &winner)
			if err != nil {
				return err
			}
			if !created {
				continue
			}
			res := tx.Model(&model.SectLotteryPrize{}).Where("id = ? AND status = ?", prize.ID, sectLotteryPrizePending).Updates(map[string]interface{}{
				"status":           sectLotteryPrizeAssigned,
				"assigned_user_id": entry.UserID,
			})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return fmt.Errorf("SECT_LOTTERY_PRIZE_STATE_CHANGED")
			}
			winners = append(winners, winner)
			prizeIndex++
		}

		unassigned = len(prizes) - len(winners)
		drawRes := tx.Model(&model.SectLottery{}).Where("id = ? AND status = ?", lotteryID, sectLotteryStatusDrawing).Updates(map[string]interface{}{
			"status":       sectLotteryStatusDrawn,
			"drawn_at":     &now,
			"entry_count":  len(entries),
			"winner_count": len(winners),
			"result_note":  fmt.Sprintf("reason=%s entries=%d prizes=%d winners=%d unassigned=%d", textfmt.FormatPlainValue(reason), len(entries), len(prizes), len(winners), unassigned),
		})
		if drawRes.Error != nil {
			return drawRes.Error
		}
		if drawRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_LOTTERY_FINAL_STATE_CHANGED")
		}
		lot.EntryCount = len(entries)
		lot.WinnerCount = len(winners)
		return storage.WriteAuditLogInTx(tx, 0, "DRAW_SECT_LOTTERY", fmt.Sprintf("%d", lotteryID), 0,
			fmt.Sprintf("宗门抽奖开奖 sect=%d entries=%d prizes=%d winners=%d reason=%s", lot.SectID, len(entries), len(prizes), len(winners), textfmt.FormatPlainValue(reason)))
	})
	if err != nil {
		return err
	}

	delivered, failed = deliverSectLotteryWinners(bot, lotteryID)
	notifySectLotteryNonWinners(bot, lotteryID)
	notifySectLotteryCreatorSummary(bot, creatorID, lot, delivered, failed, unassigned)
	return nil
}

func deliverSectLotteryWinners(bot *tgbotapi.BotAPI, lotteryID uint) (int, int) {
	var winners []model.SectLotteryWinner
	if err := storage.DB.Where("lottery_id = ? AND status IN ?", lotteryID, []string{sectLotteryWinnerAssigned, sectLotteryWinnerFailed}).Find(&winners).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖待发奖中奖者失败: lottery=%d err=%s", lotteryID, textfmt.FormatPlainError(err))
		return 0, 0
	}
	delivered := 0
	failed := 0
	for _, winner := range winners {
		ok := deliverSectLotteryWinner(bot, winner)
		if ok {
			delivered++
		} else {
			failed++
		}
	}
	return delivered, failed
}

func deliverSectLotteryWinner(bot *tgbotapi.BotAPI, winner model.SectLotteryWinner) bool {
	var lot model.SectLottery
	var prize model.SectLotteryPrize
	if err := storage.DB.Where("id = ?", winner.LotteryID).First(&lot).Error; err != nil {
		log.Printf("⚠️ 宗门抽奖发奖读取活动失败: lottery=%d winner=%d user=%d err=%s", winner.LotteryID, winner.ID, winner.UserID, textfmt.FormatPlainError(err))
		return false
	}
	if err := storage.DB.Where("id = ? AND lottery_id = ?", winner.PrizeID, winner.LotteryID).First(&prize).Error; err != nil {
		log.Printf("⚠️ 宗门抽奖发奖读取奖品失败: lottery=%d prize=%d winner=%d user=%d err=%s", winner.LotteryID, winner.PrizeID, winner.ID, winner.UserID, textfmt.FormatPlainError(err))
		return false
	}
	plain, err := decryptSectLotterySecret(prize.CodeEnc)
	if err != nil {
		if markErr := markSectLotteryDeliveryFailed(winner, "卡密解密失败"); markErr != nil {
			log.Printf("⚠️ 宗门抽奖发奖失败状态写入失败: lottery=%d winner=%d user=%d err=%s", winner.LotteryID, winner.ID, winner.UserID, textfmt.FormatPlainError(markErr))
		}
		return false
	}
	text := fmt.Sprintf("🎁 宗门福泽降临\n\n你在【%s】的宗门福利抽奖中中奖：\n%s\n\n卡密：\n%s\n\n请妥善保存，Bot 不会在群内公开此内容。", textfmt.LotteryDisplayText(lot.SectName, 80, "-"), textfmt.LotteryDisplayText(lot.Title, 80, "-"), plain)
	if err := sendNoAutoDeletePlainText(bot, winner.UserID, text); err != nil {
		if markErr := markSectLotteryDeliveryFailed(winner, textfmt.FormatTelegramSendError(err)); markErr != nil {
			log.Printf("⚠️ 宗门抽奖发奖失败状态写入失败: lottery=%d winner=%d user=%d err=%s", winner.LotteryID, winner.ID, winner.UserID, textfmt.FormatPlainError(markErr))
		}
		return false
	}
	now := time.Now()
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		winnerRes := tx.Model(&model.SectLotteryWinner{}).
			Where("id = ? AND lottery_id = ? AND prize_id = ? AND user_id = ? AND status IN ?", winner.ID, winner.LotteryID, winner.PrizeID, winner.UserID, []string{sectLotteryWinnerAssigned, sectLotteryWinnerFailed}).
			Updates(map[string]interface{}{
				"status":         sectLotteryWinnerDelivered,
				"delivery_error": "",
				"delivered_at":   &now,
			})
		if winnerRes.Error != nil {
			return winnerRes.Error
		}
		if winnerRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_LOTTERY_WINNER_DELIVERY_STATE_CHANGED")
		}
		prizeRes := tx.Model(&model.SectLotteryPrize{}).
			Where("id = ? AND lottery_id = ? AND assigned_user_id = ? AND status IN ?", prize.ID, winner.LotteryID, winner.UserID, []string{sectLotteryPrizeAssigned, sectLotteryPrizeFailed}).
			Updates(map[string]interface{}{
				"status":         sectLotteryPrizeDelivered,
				"delivery_error": "",
				"delivered_at":   &now,
			})
		if prizeRes.Error != nil {
			return prizeRes.Error
		}
		if prizeRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_LOTTERY_PRIZE_DELIVERY_STATE_CHANGED")
		}
		return nil
	})
	if err != nil {
		log.Printf("sect lottery delivery status write failed: lottery=%d winner=%d user=%d err=%s", winner.LotteryID, winner.ID, winner.UserID, textfmt.FormatPlainError(err))
		name := textfmt.TelegramNameMention(winner.UserID, storage.GroupNameIn(storage.DB, winner.UserID, winner.UserName), textfmt.TelegramNameMaxUTF16)
		telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("⚠️ 宗门抽奖 #%d 的卡密已私聊发送给 %s，但送达状态写入失败。请先核对再重发。\nTG ID：%d", winner.LotteryID, name, winner.UserID))
		return false
	}
	return true
}

func notifySectLotteryNonWinners(bot *tgbotapi.BotAPI, lotteryID uint) {
	var lot model.SectLottery
	if err := storage.DB.Where("id = ?", lotteryID).First(&lot).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖未中奖通知活动失败: lottery=%d err=%s", lotteryID, textfmt.FormatPlainError(err))
		return
	}
	var entries []model.SectLotteryEntry
	if err := storage.DB.Where("lottery_id = ?", lotteryID).Order("id asc").Find(&entries).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖未中奖参与者失败: lottery=%d err=%s", lotteryID, textfmt.FormatPlainError(err))
		return
	}
	if len(entries) == 0 {
		return
	}
	var winners []model.SectLotteryWinner
	if err := storage.DB.Select("user_id").Where("lottery_id = ?", lotteryID).Find(&winners).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖中奖者用于未中奖通知失败: lottery=%d err=%s", lotteryID, textfmt.FormatPlainError(err))
		return
	}
	winnerIDs := make(map[int64]struct{}, len(winners))
	for _, winner := range winners {
		winnerIDs[winner.UserID] = struct{}{}
	}

	sent := 0
	failed := 0
	for _, entry := range entries {
		if _, ok := winnerIDs[entry.UserID]; ok {
			continue
		}
		text := sectLotteryNonWinnerNoticeText(lot)
		if err := sendNoAutoDeletePlainText(bot, entry.UserID, text); err != nil {
			failed++
			log.Printf("⚠️ 宗门抽奖未中奖通知发送失败: lottery=%d user=%d err=%s", lotteryID, entry.UserID, textfmt.FormatTelegramSendError(err))
			continue
		}
		sent++
	}
	if sent > 0 || failed > 0 {
		log.Printf("✅ 宗门抽奖未中奖通知完成: lottery=%d sent=%d failed=%d", lotteryID, sent, failed)
	}
}

func sectLotteryNonWinnerNoticeText(lot model.SectLottery) string {
	return fmt.Sprintf("🎁 宗门福利抽奖已开奖\n\n宗门：%s\n活动：%s\n\n很遗憾，本次抽奖您未中奖。\n道友莫灰心，后续宗门福泽还会继续开放。", textfmt.LotteryDisplayText(lot.SectName, 80, "-"), textfmt.LotteryDisplayText(lot.Title, 80, "-"))
}

func markSectLotteryDeliveryFailed(winner model.SectLotteryWinner, reason string) error {
	reason = textfmt.FormatPlainValue(reason)
	return storage.DB.Transaction(func(tx *gorm.DB) error {
		winnerRes := tx.Model(&model.SectLotteryWinner{}).
			Where("id = ? AND lottery_id = ? AND prize_id = ? AND user_id = ? AND status IN ?", winner.ID, winner.LotteryID, winner.PrizeID, winner.UserID, []string{sectLotteryWinnerAssigned, sectLotteryWinnerFailed}).
			Updates(map[string]interface{}{
				"status":         sectLotteryWinnerFailed,
				"delivery_error": reason,
			})
		if winnerRes.Error != nil {
			return winnerRes.Error
		}
		if winnerRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_LOTTERY_WINNER_FAILURE_STATE_CHANGED")
		}
		prizeRes := tx.Model(&model.SectLotteryPrize{}).
			Where("id = ? AND lottery_id = ? AND assigned_user_id = ? AND status IN ?", winner.PrizeID, winner.LotteryID, winner.UserID, []string{sectLotteryPrizeAssigned, sectLotteryPrizeFailed}).
			Updates(map[string]interface{}{
				"status":         sectLotteryPrizeFailed,
				"delivery_error": reason,
			})
		if prizeRes.Error != nil {
			return prizeRes.Error
		}
		if prizeRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_LOTTERY_PRIZE_FAILURE_STATE_CHANGED")
		}
		return nil
	})
}

func showSectLotteryList(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	if !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, msg.Chat.ID, "宗门抽奖请私聊 Bot 查看和管理。")
		return
	}
	member, _, err := sectLotteryCreatorContext(msg.From.ID)
	if err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, sectLotteryActionErrorText(err))
		return
	}
	var lots []model.SectLottery
	if err := storage.DB.Where("sect_id = ?", member.SectID).Order("created_at desc").Limit(10).Find(&lots).Error; err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 查询宗门抽奖失败，请稍后再试。")
		return
	}
	if len(lots) == 0 {
		telegram.SendPlainText(bot, msg.Chat.ID, "当前宗门暂无抽奖活动。")
		return
	}
	var b strings.Builder
	b.WriteString("🎁 宗门抽奖\n\n")
	for _, lot := range lots {
		b.WriteString(fmt.Sprintf("#%d %s\n状态：%s 参与：%d 奖品：%d\n", lot.ID, textfmt.LotteryDisplayText(lot.Title, 80, "-"), sectLotteryStatusText(lot.Status), lot.EntryCount, lot.PrizeCount))
		if lot.Status == sectLotteryStatusActive {
			if lot.Mode == sectLotteryModeCount {
				b.WriteString(fmt.Sprintf("开奖：满 %d 人\n", lot.TargetEntryCount))
			} else if lot.DrawAt != nil {
				b.WriteString("开奖：" + lot.DrawAt.Format("2006-01-02 15:04") + "\n")
			}
			b.WriteString(fmt.Sprintf("参与："+textfmt.Copyable("参加宗门抽奖 %d")+"\n", lot.ID))
		}
		b.WriteString("\n")
	}
	telegram.SendPlainText(bot, msg.Chat.ID, strings.TrimSpace(b.String()))
}

func handleSectLotteryDetailCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawID string) {
	lot, ok := loadSectLotteryForOperator(bot, msg, rawID)
	if !ok {
		return
	}
	var entries int64
	var winners []model.SectLotteryWinner
	var prizes []model.SectLotteryPrize
	if err := storage.DB.Model(&model.SectLotteryEntry{}).Where("lottery_id = ?", lot.ID).Count(&entries).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖参与人数失败: lottery=%d err=%s", lot.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 查询宗门抽奖失败，请稍后再试。")
		return
	}
	if err := storage.DB.Where("lottery_id = ?", lot.ID).Order("id asc").Find(&winners).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖中奖记录失败: lottery=%d err=%s", lot.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 查询宗门抽奖失败，请稍后再试。")
		return
	}
	if err := storage.DB.Where("lottery_id = ?", lot.ID).Order("id asc").Find(&prizes).Error; err != nil {
		log.Printf("⚠️ 查询宗门抽奖奖品记录失败: lottery=%d err=%s", lot.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 查询宗门抽奖失败，请稍后再试。")
		return
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("🎁 宗门抽奖 #%d\n\n活动：%s\n状态：%s\n参与：%d\n奖品：%d\n", lot.ID, textfmt.LotteryDisplayText(lot.Title, 80, "-"), sectLotteryStatusText(lot.Status), entries, len(prizes)))
	if lot.Mode == sectLotteryModeCount {
		b.WriteString(fmt.Sprintf("开奖：满 %d 人\n", lot.TargetEntryCount))
	} else if lot.DrawAt != nil {
		b.WriteString("开奖：" + lot.DrawAt.Format("2006-01-02 15:04") + "\n")
	}
	if len(winners) > 0 {
		b.WriteString("\n中奖记录：\n")
		names := storage.LoadGroupNames(storage.DB, winners, func(winner model.SectLotteryWinner) int64 { return winner.UserID })
		for _, w := range winners {
			name := textfmt.TelegramNameMention(w.UserID, names.Or(w.UserID, w.UserName), 40)
			b.WriteString(fmt.Sprintf("- %s（TG ID：%d） 状态:%s\n", name, w.UserID, sectLotteryWinnerStatusText(w.Status)))
		}
	}
	telegram.SendLongPlainText(bot, msg.Chat.ID, strings.TrimSpace(b.String()))
}

func handleRetrySectLotteryDeliveryCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawID string) {
	lot, ok := loadSectLotteryForOperator(bot, msg, rawID)
	if !ok {
		return
	}
	if lot.Status != sectLotteryStatusDrawn {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 只有已开奖的宗门抽奖可以重发失败奖品。")
		return
	}
	result := background.Submit(fmt.Sprintf("sect_lottery_delivery:%d", lot.ID), func() {
		if _, ok := loadSectLotteryForOperator(bot, msg, rawID); !ok {
			return
		}
		delivered, failed := deliverSectLotteryWinners(bot, lot.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 重发完成\n成功：%d\n失败：%d", delivered, failed))
	})
	replyBackgroundSubmission(bot, msg.Chat.ID, result, "宗门抽奖投递")
}

func handleRemindSectLotteryMembersCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawID string) {
	lot, ok := loadSectLotteryForOperator(bot, msg, rawID)
	if !ok {
		return
	}
	if lot.Status != sectLotteryStatusActive {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 只有可参与中的宗门抽奖可以补发成员提醒。")
		return
	}
	result := background.Submit(fmt.Sprintf("sect_lottery_delivery:%d", lot.ID), func() {
		if _, ok := loadSectLotteryForOperator(bot, msg, rawID); !ok {
			return
		}
		success, failed := remindSectLotteryMembers(bot, lot.ID)
		telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 宗门抽奖提醒已补发\n成功：%d\n失败：%d", success, failed))
	})
	replyBackgroundSubmission(bot, msg.Chat.ID, result, "宗门抽奖投递")
}

func handleCancelSectLotteryCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawID string) {
	lot, ok := loadSectLotteryForOperator(bot, msg, rawID)
	if !ok {
		return
	}
	if lot.Status != sectLotteryStatusActive {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 只有未开奖的宗门抽奖可以取消。")
		return
	}
	if err := cancelSectLottery(lot, msg.From.ID); err != nil {
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 取消宗门抽奖失败："+textfmt.FormatPlainError(err))
		return
	}
	telegram.SendPlainText(bot, msg.Chat.ID, fmt.Sprintf("✅ 已取消宗门抽奖 #%d。", lot.ID))
}

func cancelSectLottery(lot model.SectLottery, actorID int64) error {
	return storage.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.SectLottery{}).Where("id = ? AND status = ?", lot.ID, sectLotteryStatusActive).Update("status", sectLotteryStatusCancelled)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrLotteryNotActive
		}
		return storage.WriteAuditLogInTx(tx, actorID, "CANCEL_SECT_LOTTERY", fmt.Sprintf("%d", lot.ID), 0, fmt.Sprintf("取消宗门抽奖 sect=%d title=%s", lot.SectID, textfmt.FormatPlainValue(lot.Title)))
	})
}
