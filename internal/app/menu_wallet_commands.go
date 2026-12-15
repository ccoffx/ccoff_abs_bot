package app

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/market"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) menuWallet() bool {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if strings.Contains(text, "签到") {
		account.HandleUserSignIn(bot, msg)
		return true
	}

	if account.IsWealthLeaderboardCommand(text) {
		account.HandleWealthLeaderboardCommand(bot, msg)
		return true
	}

	if text == "卡密回收" || text == "回收卡密" {
		if err := market.CheckCodeCashoutEnabled(storage.DB); err != nil {
			sendCodeCashoutUnavailable(bot, msg, err)
			telegram.ClearSession(userID)
			return true
		}
		if _, _, err := storage.EnsureUserWallet(msg.From); err != nil {
			log.Printf("❌ 卡密回收钱包初始化失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, chatID, "❌ 钱包初始化失败，请稍后重试。")
			return true
		}
		session.SetStep(codeCashoutInputStep)
		telegram.UserSessions.Store(userID, session)
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("♻️ 本服卡密回收\n\n支持本 Bot 生成且尚未使用的邀请码和续期卡，按当前系统定价的 60%% 回收。回收后卡密永久失效。\n\n请发送完整卡密，每行一张。可混合提交，单次最多 %d 张。\n发送“"+textfmt.Copyable("取消")+"”退出。", market.MaxCodeCashoutBatchSize))
		return true
	}

	if strings.Contains(text, "兑换") {
		if replayPendingExchangeCode(bot, userID) {
			telegram.ClearSession(userID)
			return true
		}
		u, _, walletErr := storage.EnsureUserWallet(msg.From)
		if walletErr != nil {
			log.Printf("❌ 创建幽灵钱包失败: user=%d err=%s", userID, textfmt.FormatPlainError(walletErr))
			telegram.ReplyText(bot, chatID, "❌ 钱包初始化失败，请稍后重试。")
			return true
		}
		invPrice, invPriceErr := storage.GetConfigIntChecked("invite_price", 300)
		renPrice, renPriceErr := storage.GetConfigIntChecked("renew_price", 150)
		if invPriceErr != nil || renPriceErr != nil {
			log.Printf("⚠️ 兑换商城价格配置读取失败: user=%d invite_err=%s renew_err=%s", userID, textfmt.FormatPlainError(invPriceErr), textfmt.FormatPlainError(renPriceErr))
			telegram.ReplyText(bot, chatID, "❌ 价格配置暂时读取失败，请稍后重试。")
			return true
		}
		session.SetStep("WAITING_EXCHANGE_CHOICE")
		telegram.ReplyText(bot, chatID, fmt.Sprintf("🪙 **欢迎光临积分福利商城**\n您的可用资产: `%d` 积分\n\n请回复对应的数字进行操作：\n[1] 消耗 **%d** 积分 -> 兑换【邀请码】\n[2] 消耗 **%d** 积分 -> 兑换【30天续期卡】\n\n丹药与奇珍请从一级菜单进入【🏪 聚宝斋】。\n输入 `取消` 退出。", u.Points, invPrice, renPrice))
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "乾坤袋") {
		var items []model.Inventory
		if err := storage.DB.Where("user_id = ? AND quantity > 0", userID).Find(&items).Error; err != nil {
			log.Printf("⚠️ 乾坤袋读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "🎒 乾坤袋暂时读取失败，请稍后重试。")
			return true
		}

		if len(items) == 0 {
			telegram.ReplyText(bot, chatID, "🎒 **【我的乾坤袋】**\n\n🫙 里面空空如也...\n👉 请从一级菜单进入【🏪 聚宝斋】选购天地奇珍。")
			return true
		}

		msgText := "🎒 **【我的乾坤袋】**\n\n"
		for i, item := range items {
			msgText += fmt.Sprintf("**[%d]** %s - 拥有数量: `%d`\n", i+1, textfmt.InventoryItemMarkdownName(item.ItemName), item.Quantity)
			if effectLine := game.PillEffectMarkdownLine(item.ItemName); effectLine != "" {
				msgText += "  " + effectLine + "\n"
			}
			// 将序号与物品名称绑定，存入缓存供下一步读取
			session.SetTemp(fmt.Sprintf("inv_item_%d", i+1), item.ItemName)
		}
		msgText += "\n👉 **请输入你要使用的物品序号 (如 `1`)，或输入 `取消` 退出。**"

		// 🚨🚨🚨 核心修复：加上这一行，把拼接好的背包界面发出来！
		telegram.ReplyText(bot, chatID, msgText)

		session.SetStep("WAITING_INVENTORY_ACTION")
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if text == "补领盲盒" {
		if err := activity.RecoverBlindBoxResult(bot, userID); err != nil {
			telegram.ReplyText(bot, chatID, "❌ 暂无可补领记录或发送失败，请稍后重试。")
		}
		return true
	}

	if text == "权益盲盒" {
		u, _, walletErr := storage.EnsureUserWallet(msg.From)
		if walletErr != nil {
			log.Printf("❌ 创建幽灵钱包失败: user=%d err=%s", userID, textfmt.FormatPlainError(walletErr))
			telegram.ReplyText(bot, chatID, "❌ 钱包初始化失败，请稍后重试。")
			return true
		}
		var pending int64
		if err := storage.DB.Model(&model.BlindBoxReceipt{}).Where("user_id = ? AND delivered_at IS NULL", userID).Count(&pending).Error; err != nil {
			telegram.ReplyText(bot, chatID, "❌ 盲盒记录读取失败，请稍后重试。")
			return true
		}
		if pending > 0 {
			if err := activity.DeliverBlindBoxResult(bot, userID); err != nil {
				telegram.ReplyText(bot, chatID, "⚠️ 奖励已保存，请稍后发送 `补领盲盒` 重试，不会再次扣积分。")
			}
			return true
		}
		if u.Points < activity.BlindBoxCost {
			telegram.ReplyText(bot, chatID, fmt.Sprintf("🎁 开启权益盲盒需要 %d 积分，您当前余额为 %d 积分。\n\n💡 **新人指引**：赶紧去点击面板上的【📆 每日签到】白嫖第一桶金吧！", activity.BlindBoxCost, u.Points))
			return true
		}

		session.SetStep("WAITING_CONFIRM_BLIND_BOX")
		telegram.ReplyText(bot, chatID, fmt.Sprintf("🎁 **权益盲盒确认**\n\n个人抽取续期卡或邀请码，每次必有奖励，最低为 1 天续期卡。\n\n开启一次将扣除 `%d` 积分。\n当前余额：`%d` 积分\n扣除后余额：`%d` 积分\n\n确认开启请回复：`确认开启权益盲盒`\n取消请回复：`取消`。", activity.BlindBoxCost, u.Points, u.Points-activity.BlindBoxCost))
		telegram.UserSessions.Store(userID, session)
		return true
	}

	if strings.Contains(text, "报告") {
		var u model.User
		userErr := storage.DB.Where("telegram_id = ?", userID).First(&u).Error
		if userErr == nil && u.AbsUserID != "" {
			telegram.ReplyText(bot, chatID, "🔍 正在提取您的战绩...")
			reportStr := game.FetchReportAndCheckUpgrade(bot, userID, u.AbsUserID)
			telegram.ReplyText(bot, chatID, reportStr)
		} else if userErr == nil || errors.Is(userErr, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "⚠️ 您只有幽灵钱包，请先注册/绑定真实听书账号。")
		} else {
			log.Printf("⚠️ 听书报告入口读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(userErr))
			telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后再试。")
		}
		return true
	}

	return false
}
