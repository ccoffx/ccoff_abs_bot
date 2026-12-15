package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleRedPoints() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	pts, err := strconv.Atoi(text)
	if err != nil || pts < 10 {
		telegram.ReplyText(bot, chatID, "❌ 金额不规范，最少 10 积分：")
		return
	}
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		log.Printf("⚠️ 发红包前钱包读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 钱包读取失败，请稍后重新输入红包金额。")
		return
	}
	if u.Points < pts {
		telegram.ReplyText(bot, chatID, "❌ 您钱包里的可用积分不足。")
		telegram.ClearSession(userID)
		return
	}
	session.SetTemp("red_points", text)
	session.SetStep("WAITING_RED_COUNT")
	telegram.ReplyText(bot, chatID, "🔢 请输入裂变分发的 **红包总个数** (3-100)：")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleRedCount() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	count, err := strconv.Atoi(text)
	if err != nil || !activity.ValidRedPacketCount(count) {
		telegram.ReplyText(bot, chatID, "❌ 个数限制在 3 ~ 100 个之间：")
		return
	}

	pts, err := strconv.Atoi(session.GetTemp("red_points"))
	if err != nil || pts < 10 {
		telegram.ReplyText(bot, chatID, "❌ 红包金额异常，请重新发起红包。")
		telegram.ClearSession(userID)
		return
	}
	if pts < count {
		telegram.ReplyText(bot, chatID, "❌ 红包总积分不能小于红包个数，每个红包至少需要 1 积分。")
		return
	}

	cleanSender := textfmt.EscapeMarkdown(textfmt.GetTelegramDisplayName(msg.From))

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		txRedID := ""
		// 1. 创建红包。ID 碰撞时重试；后续扣分失败会回滚红包记录。
		for i := 0; i < 5; i++ {
			candidateID := "HB-" + security.GenerateRandomCode(10)

			packet := model.RedPacket{
				ID:          candidateID,
				SenderID:    userID,
				SenderName:  cleanSender,
				TotalPoints: pts,
				Count:       count,
				LeftCount:   count,
				LeftPoints:  pts,
				CreatedAt:   time.Now(),
			}
			err := storage.CreateRedPacketInTx(tx, &packet)

			if err == nil {
				txRedID = candidateID
				break
			}

			if storage.IsUniqueConstraintError(err) {
				continue
			}

			return err
		}

		if txRedID == "" {
			return storage.ErrCreateRedPacketFailed
		}

		// 2. 原子扣除发包人积分并写入流水。流水和红包创建同事务，避免账实不一致。
		if err := storage.ApplyPointDeltaInTx(
			tx,
			userID,
			-pts,
			"redpacket_send",
			fmt.Sprintf("发放积分红包，消耗 %d 积分", pts),
			"redpacket",
			txRedID,
		); err != nil {
			if errors.Is(err, storage.ErrPointsNotEnough) {
				return storage.ErrInsufficientPoints
			}
			return err
		}

		return nil
	})

	if err != nil {
		switch storage.AssetCreationErrorCode(err) {
		case "USER_NOT_FOUND":
			telegram.ReplyText(bot, chatID, "❌ 未检测到您的积分账户，请先完成注册、绑定或签到初始化账户。")
		case "INSUFFICIENT_POINTS":
			telegram.ReplyText(bot, chatID, "❌ 发包过程中积分不足。")
		case "CREATE_REDPACKET_FAILED":
			telegram.ReplyText(bot, chatID, "❌ 红包编号生成失败，本次交易未扣除积分，请稍后重试。")
		default:
			log.Printf("❌ 发红包事务失败: user=%d points=%d count=%d err=%s", userID, pts, count, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 红包创建失败，本次交易未扣除积分，请稍后重试。")
		}

		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, "🚀 **红包打包成功！**\n📢 机器人已在大群同步发放。")

	telegram.SyncRedPacketNotices(bot, config.AppConfig.NoticeGroupID)

	telegram.ClearSession(userID)

}
