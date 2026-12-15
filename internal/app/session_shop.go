package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleSetInvitePrice() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	price, err := strconv.Atoi(text)
	if err != nil || price < 0 || price > 100000 {
		telegram.ReplyText(bot, chatID, "❌ 金额格式错误，请输入 0-100000 之间的整数：")
		return
	}

	oldPrice, err := storage.GetConfigIntChecked("invite_price", 300)
	if err != nil {
		log.Printf("⚠️ 邀请码价格配置读取失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 邀请码价格配置暂时读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("invite_price_new", strconv.Itoa(price))
	session.SetTemp("invite_price_old", strconv.Itoa(oldPrice))
	r.handleSetInvitePriceReason()
}

func (r privateRequest) handleSetInvitePriceReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	price, err := strconv.Atoi(session.GetTemp("invite_price_new"))
	if err != nil || price < 0 || price > 100000 {
		telegram.ReplyText(bot, chatID, "❌ 价格会话状态异常，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}

	oldPrice, err := storage.GetConfigIntChecked("invite_price", 300)
	if err != nil {
		log.Printf("⚠️ 邀请码价格二次确认读取配置失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 邀请码价格配置暂时读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	session.SetTemp("invite_price_reason", reason)
	session.SetStep("WAITING_CONFIRM_SET_INVITE_PRICE")
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **邀请码价格二次确认**\n\n当前售价：`%d` 积分\n新售价：`%d` 积分\n原因：`%s`\n\n确认更新请回复：`确认设置邀请码价格`\n取消请回复：`取消`",
		oldPrice,
		price,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmSetInvitePrice() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认设置邀请码价格" {
		telegram.ReplyText(bot, chatID, "🛑 已取消设置邀请码价格。")
		telegram.ClearSession(userID)
		return
	}

	price, err := strconv.Atoi(session.GetTemp("invite_price_new"))
	if err != nil || price < 0 || price > 100000 {
		telegram.ReplyText(bot, chatID, "❌ 价格会话状态异常，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("invite_price_reason")

	if _, err := setConfigIntWithAudit(userID, "invite_price", price, 300, "SET_INVITE_PRICE", "invite_price", reason); err != nil {
		log.Printf("⚠️ 设置邀请码价格失败: actor=%d price=%d err=%s", userID, price, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 邀请码价格更新失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("✅ **管理面板配置成功：邀请码售价已变更为 %d 积分！**", price))
	telegram.ClearSession(userID)
}

func (r privateRequest) handleConfirmBreakthrough() {
	bot := r.bot
	msg := r.msg
	session := r.session
	text := r.text
	game.HandleBreakthroughConfirmation(bot, msg, session, text)
}

func (r privateRequest) handleCodeCashoutInput() {
	bot := r.bot
	msg := r.msg
	session := r.session
	text := r.text
	quoteCodeCashout(bot, msg, session, text)
}

func (r privateRequest) handleCodeCashoutConfirm() {
	bot := r.bot
	msg := r.msg
	session := r.session
	text := r.text
	confirmCodeCashout(bot, msg, session, text)
}

func (r privateRequest) handleConfirmBlindBox() {
	bot := r.bot
	msg := r.msg
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text == "确认开启权益盲盒" {
		_, broadcastMsg, err := activity.ExecuteBlindBoxOpen(msg.From)
		if err != nil {
			if errors.Is(err, storage.ErrPointsNotEnough) {
				telegram.ReplyText(bot, chatID, "❌ 您的积分储备余额不足，开盒失败。")
			} else {
				log.Printf("❌ 权益盲盒事务失败: user=%d cost=%d err=%s", userID, activity.BlindBoxCost, textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 奖品生成触发底层碰撞保护，为您中止交易。\n💰 本次操作未扣除您的任何积分。")
			}
			telegram.ClearSession(userID)
			return
		}

		if err := activity.DeliverBlindBoxResult(bot, userID); err != nil {
			log.Printf("盲盒结果送达失败，已保留补领记录: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "⚠️ 奖励已保存，请发送 `补领盲盒` 重新获取，本次补领不会扣积分。")
			telegram.ClearSession(userID)
			return
		}
		if broadcastMsg != "" && config.AppConfig.NoticeGroupID != 0 {
			telegram.SendGroupAutoDeleteMessage(bot, config.AppConfig.NoticeGroupID, broadcastMsg)
		}
	} else {
		telegram.ReplyText(bot, chatID, "🛑 已取消开启权益盲盒。")
	}
	telegram.ClearSession(userID)
}

func (r privateRequest) handleShopBuy() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	item, exists := treasureShopItemFromText(text)
	if !exists {
		telegram.ReplyText(bot, chatID, "❌ 输入序号有误，请重新输入或发送 `取消`：")
		return
	}
	session.SetTemp("buy_item_name", item.Name)
	session.SetTemp("buy_item_price", strconv.Itoa(item.Price))
	session.SetStep("WAITING_CONFIRM_SHOP_BUY")
	telegram.ReplyText(bot, chatID, treasureShopBuyConfirmMarkdownText(item)+"\n👉 请回复 `确认购买` 或 `取消`。")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmShopBuy() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text == "确认购买" {
		shopItemName := session.GetTemp("buy_item_name")
		price, err := strconv.Atoi(session.GetTemp("buy_item_price"))
		if err != nil || price <= 0 {
			telegram.ReplyText(bot, chatID, "❌ 聚宝斋购买会话异常，已中止。请重新发起购买。")
			telegram.ClearSession(userID)
			return
		}

		if err := purchaseTreasureShopItem(userID, shopItemName, price); err != nil {
			if errors.Is(err, storage.ErrInsufficientPoints) {
				telegram.ReplyText(bot, chatID, "❌ 您的积分不足，购买失败。")
			} else {
				telegram.ReplyText(bot, chatID, "❌ 交易异常，购买失败，请稍后重试。")
			}
		} else {
			telegram.ReplyText(bot, chatID, treasureShopBuySuccessMarkdownText(shopItemName))
		}
	} else {
		telegram.ReplyText(bot, chatID, "🛑 已取消购买。")
	}
	telegram.ClearSession(userID)
}

func (r privateRequest) handleInventoryAction() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	itemName := session.GetTemp(fmt.Sprintf("inv_item_%s", text))
	if itemName == "" {
		telegram.ReplyText(bot, chatID, "❌ 输入序号有误，请重新输入或发送 `取消`：")
		return
	}

	// 🛡️ 防呆机制：拦截破境丹，提醒自动消耗
	if strings.Contains(itemName, "丹") && itemName != "回气丹" && itemName != "青灵养气丹" {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("⚠️ **【%s】** 是渡劫破阶专用丹药。\n👉 *无需手动吞服*，请在达到当前大境界巅峰时直接发送 `突破` 指令，天道雷劫降临时系统会自动吞服！", textfmt.InventoryItemMarkdownName(itemName)))
		telegram.ClearSession(userID)
		return
	}

	// 🧪 经验丹丹毒测算拦截。
	if periodStart, _, maxCount, cycleName, addHours, ok := game.GetManualPillUsageConfig(itemName, time.Now()); ok {
		usedCount, err := game.CountManualPillUsage(userID, itemName, periodStart)
		if err != nil {
			log.Printf("⚠️ 查询丹药服用额度失败: user=%d item=%s err=%s", userID, textfmt.FormatPlainValue(itemName), textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 丹毒沉淀读取失败，暂不能吞服丹药，请稍后重试。")
			telegram.ClearSession(userID)
			return
		}

		if int(usedCount) >= maxCount {
			telegram.ReplyText(bot, chatID, fmt.Sprintf("🩸 **丹毒警告**：您%s服用【%s】已达上限 (%d/%d次)，继续吞服恐会爆体而亡！", cycleName, textfmt.InventoryItemMarkdownName(itemName), usedCount, maxCount))
			telegram.ClearSession(userID)
			return
		}

		session.SetTemp("use_item_name", itemName)
		session.SetTemp("use_item_hours", fmt.Sprintf("%.1f", addHours))
		session.SetTemp("use_item_cycle", cycleName)
		session.SetTemp("use_item_count", fmt.Sprintf("%d", usedCount))
		session.SetTemp("use_item_max", fmt.Sprintf("%d", maxCount))

		session.SetStep("WAITING_CONFIRM_USE_ITEM")
		telegram.ReplyText(bot, chatID, fmt.Sprintf("🔮 **使用确认**：您正准备吞服 **【%s】**。\n⚠️ *%s已服药 (%d/%d) 次，吞服后修为将暴涨 `%.1f` 小时！*\n👉 请回复 `确认使用` 或 `取消`。", textfmt.InventoryItemMarkdownName(itemName), cycleName, usedCount, maxCount, addHours))
		telegram.UserSessions.Store(userID, session)
	}
}

func (r privateRequest) handleConfirmUseItem() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text == "确认使用" {
		itemName := session.GetTemp("use_item_name")

		now := time.Now()
		_, periodKey, maxCount, cycleName, addHours, ok := game.GetManualPillUsageConfig(itemName, now)
		if !ok {
			telegram.ReplyText(bot, chatID, "❌ 该物品不可手动吞服。")
			telegram.ClearSession(userID)
			return
		}

		// 🛡️ 高并发原子更新消耗引擎：
		// 1. 初始化本周期额度记录。
		// 2. used_count < maxCount 时才能 +1。
		// 3. 扣背包库存。
		// 4. 写使用日志。
		// 5. 增加丹药修为加成。
		// 这些动作在同一个事务里，任何一步失败都会回滚。
		err := storage.DB.Transaction(func(tx *gorm.DB) error {
			if err := account.CreateItemUsageQuotaIfMissingInTx(tx, &model.ItemUsageQuota{
				UserID:    userID,
				ItemName:  itemName,
				PeriodKey: periodKey,
				UsedCount: 0,
			}); err != nil {
				return err
			}

			quotaRes := tx.Model(&model.ItemUsageQuota{}).
				Where("user_id = ? AND item_name = ? AND period_key = ? AND used_count < ?", userID, itemName, periodKey, maxCount).
				UpdateColumn("used_count", gorm.Expr("used_count + 1"))

			if quotaRes.Error != nil {
				return quotaRes.Error
			}

			if quotaRes.RowsAffected == 0 {
				return storage.ErrUsageLimitReached
			}

			res := tx.Model(&model.Inventory{}).
				Where("user_id = ? AND item_name = ? AND quantity > 0", userID, itemName).
				UpdateColumn("quantity", gorm.Expr("quantity - 1"))

			if res.Error != nil {
				return res.Error
			}

			if res.RowsAffected == 0 {
				return storage.ErrItemNotEnough
			}

			usageLog := model.ItemUsageLog{
				UserID:   userID,
				ItemName: itemName,
				UsedAt:   now,
			}
			if err := account.CreateItemUsageLogInTx(tx, &usageLog); err != nil {
				return err
			}

			return account.ApplyPillAudioTimeInTx(tx, userID, addHours)
		})

		if err != nil {
			if errors.Is(err, storage.ErrUsageLimitReached) {
				telegram.ReplyText(bot, chatID, fmt.Sprintf("🩸 **丹毒警告**：您%s服用【%s】已达上限，不能继续吞服。", cycleName, textfmt.InventoryItemMarkdownName(itemName)))
			} else if errors.Is(err, storage.ErrItemNotEnough) {
				telegram.ReplyText(bot, chatID, "❌ 吞服失败，乾坤袋内该物品余量不足。")
			} else {
				log.Printf("⚠️ 吞服丹药事务失败: user=%d item=%s err=%s", userID, textfmt.FormatPlainValue(itemName), textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 吞服失败，系统繁忙，请稍后重试。")
			}
		} else {
			cul := game.GetOrCreateCultivation(userID)
			newRealm := "`读取失败`"
			if cul != nil {
				game.SyncCultivationRealm(cul)
				newRealm = game.GetRealmName(cul)
			} else {
				log.Printf("⚠️ 吞服丹药成功后斗气档案读取失败: user=%d item=%s", userID, textfmt.FormatPlainValue(itemName))
			}
			telegram.ReplyText(bot, chatID, fmt.Sprintf("✨ **吞服成功！**\n\n磅礴的药力在体内化开，您的总修为凭空增加了 `%.1f` 小时！\n📿 当前境界：**%s**", addHours, newRealm))
		}
	} else {
		telegram.ReplyText(bot, chatID, "🛑 已取消吞服。")
	}
	telegram.ClearSession(userID)
}

func (r privateRequest) handleSetRenewPrice() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	price, err := strconv.Atoi(text)
	if err != nil || price < 0 || price > 100000 {
		telegram.ReplyText(bot, chatID, "❌ 金额格式错误，请输入 0-100000 之间的整数：")
		return
	}

	oldPrice, err := storage.GetConfigIntChecked("renew_price", 150)
	if err != nil {
		log.Printf("⚠️ 续期卡价格配置读取失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 续期卡价格配置暂时读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("renew_price_new", strconv.Itoa(price))
	session.SetTemp("renew_price_old", strconv.Itoa(oldPrice))
	r.handleSetRenewPriceReason()
}

func (r privateRequest) handleSetRenewPriceReason() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason

	price, err := strconv.Atoi(session.GetTemp("renew_price_new"))
	if err != nil || price < 0 || price > 100000 {
		telegram.ReplyText(bot, chatID, "❌ 价格会话状态异常，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}

	oldPrice, err := storage.GetConfigIntChecked("renew_price", 150)
	if err != nil {
		log.Printf("⚠️ 续期卡价格二次确认读取配置失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 续期卡价格配置暂时读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	session.SetTemp("renew_price_reason", reason)
	session.SetStep("WAITING_CONFIRM_SET_RENEW_PRICE")
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **续期卡价格二次确认**\n\n当前售价：`%d` 积分\n新售价：`%d` 积分\n原因：`%s`\n\n确认更新请回复：`确认设置续期卡价格`\n取消请回复：`取消`",
		oldPrice,
		price,
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleConfirmSetRenewPrice() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	if text != "确认设置续期卡价格" {
		telegram.ReplyText(bot, chatID, "🛑 已取消设置续期卡价格。")
		telegram.ClearSession(userID)
		return
	}

	price, err := strconv.Atoi(session.GetTemp("renew_price_new"))
	if err != nil || price < 0 || price > 100000 {
		telegram.ReplyText(bot, chatID, "❌ 价格会话状态异常，已中止。请重新发起设置流程。")
		telegram.ClearSession(userID)
		return
	}
	reason := session.GetTemp("renew_price_reason")

	if _, err := setConfigIntWithAudit(userID, "renew_price", price, 150, "SET_RENEW_PRICE", "renew_price", reason); err != nil {
		log.Printf("⚠️ 设置续期卡价格失败: actor=%d price=%d err=%s", userID, price, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 续期卡价格更新失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("✅ **管理面板配置成功：续期卡售价已变更为 %d 积分！**", price))
	telegram.ClearSession(userID)

}
