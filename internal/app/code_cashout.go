package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/market"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	codeCashoutInputStep   = "WAITING_CODE_CASHOUT_INPUT"
	codeCashoutConfirmStep = "WAITING_CODE_CASHOUT_CONFIRM"
	codeCashoutQuotesKey   = "cashout_quotes"
)

func quoteCodeCashout(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState, text string) {
	chatID, userID := msg.Chat.ID, msg.From.ID
	var codes []string
	for _, line := range strings.Split(text, "\n") {
		if code := strings.TrimSpace(line); code != "" {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 || len(codes) > market.MaxCodeCashoutBatchSize {
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("❌ 请发送 1 至 %d 张完整卡密，每行一张。", market.MaxCodeCashoutBatchSize))
		return
	}

	quotes, err := market.InspectCodeCashoutBatch(codes, userID)
	if err != nil {
		switch {
		case errors.Is(err, market.ErrCodeCashoutDisabled):
			sendCodeCashoutUnavailable(bot, msg, err)
			telegram.ClearSession(userID)
		case errors.Is(err, market.ErrCodeCashoutDuplicate):
			telegram.SendPlainText(bot, chatID, "❌ "+cashoutItemLabel(err)+"卡密重复。请去掉重复项后重新发送。")
		case errors.Is(err, storage.ErrCodeOwnerMismatch):
			telegram.SendPlainText(bot, chatID, "❌ "+cashoutItemLabel(err)+"卡密仅限当前持有人回收。请核对后重新发送。")
		case errors.Is(err, market.ErrCodeCashoutInvalid):
			telegram.SendPlainText(bot, chatID, "❌ "+cashoutItemLabel(err)+"卡密无效、已使用或已回收。请核对后重新发送。")
		case errors.Is(err, market.ErrCodeCashoutPriceInvalid):
			telegram.SendPlainText(bot, chatID, "❌ "+cashoutItemLabel(err)+"卡密无法计算有效回收积分，本次回收已中止。")
			telegram.ClearSession(userID)
		default:
			log.Printf("❌ 卡密回收预检失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, chatID, "❌ 卡密状态或回收价格读取失败，请稍后重试。")
			telegram.ClearSession(userID)
		}
		return
	}

	encoded, err := json.Marshal(quotes)
	if err != nil {
		log.Printf("❌ 卡密回收报价保存失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "❌ 报价保存失败，请重新发起卡密回收。")
		telegram.ClearSession(userID)
		return
	}
	var reply strings.Builder
	if len(quotes) == 1 {
		quote := quotes[0]
		fmt.Fprintf(&reply, "♻️ 本服卡密回收确认\n\n类型：%s\n卡密：%s\n回收所得：%d 积分\n\n确认后该卡密将永久失效，无法充值、交易或恢复。", quote.Name, quote.Preview, quote.Points)
	} else {
		fmt.Fprintf(&reply, "♻️ 批量卡密回收确认（%d 张）\n\n", len(quotes))
		total := 0
		for i, quote := range quotes {
			fmt.Fprintf(&reply, "%d. %s %s · %d 积分\n", i+1, quote.Name, quote.Preview, quote.Points)
			total += quote.Points
		}
		fmt.Fprintf(&reply, "\n合计：%d 积分\n\n确认后整批卡密将永久失效。若任一卡密无法回收，整批取消。", total)
	}

	instructions := "\n\n确认请回复：" + textfmt.Copyable("确认回收卡密") + "\n取消请回复：" + textfmt.Copyable("取消")
	if _, err := telegram.SendAutoDelete(bot, tgbotapi.NewMessage(chatID, reply.String()+instructions)); err != nil {
		log.Printf("❌ 卡密回收报价发送失败: user=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
		telegram.SendPlainText(bot, chatID, "❌ 回收报价发送失败，请重新发送卡密以获取报价。")
		return
	}
	session.SetTemp(codeCashoutQuotesKey, string(encoded))
	session.SetStep(codeCashoutConfirmStep)
}

func confirmCodeCashout(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState, text string) {
	chatID, userID := msg.Chat.ID, msg.From.ID
	if text != "确认回收卡密" {
		telegram.SendPlainText(bot, chatID, "请回复“"+textfmt.Copyable("确认回收卡密")+"”，或发送“"+textfmt.Copyable("取消")+"”退出。")
		return
	}
	defer telegram.ClearSession(userID)

	var quotes []market.CodeCashoutQuote
	if err := json.Unmarshal([]byte(session.GetTemp(codeCashoutQuotesKey)), &quotes); err != nil || len(quotes) == 0 {
		telegram.SendPlainText(bot, chatID, "❌ 回收确认会话已失效，请重新发起卡密回收。")
		return
	}

	awarded, err := market.ExecuteCodeCashoutBatch(userID, quotes)
	if err != nil {
		switch {
		case errors.Is(err, market.ErrCodeCashoutDisabled):
			sendCodeCashoutUnavailable(bot, msg, err)
		case errors.Is(err, storage.ErrCodeOwnerMismatch):
			telegram.SendPlainText(bot, chatID, "❌ "+cashoutItemLabel(err)+"卡密仅限当前持有人回收。本次未回收任何卡密。")
		case errors.Is(err, market.ErrCodeCashoutInvalid):
			telegram.SendPlainText(bot, chatID, "❌ "+cashoutItemLabel(err)+"卡密已被使用、回收或状态发生变化。本次未回收任何卡密。")
		case errors.Is(err, market.ErrCodeCashoutPriceChanged):
			telegram.SendPlainText(bot, chatID, "⚠️ "+cashoutItemLabel(err)+"卡密的回收价已变化。本次未回收任何卡密，请重新发起以确认最新价格。")
		case errors.Is(err, market.ErrCodeCashoutPriceInvalid):
			telegram.SendPlainText(bot, chatID, "❌ "+cashoutItemLabel(err)+"卡密无法计算有效回收积分，本次回收已中止。")
		default:
			log.Printf("❌ 卡密回收事务失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.SendPlainText(bot, chatID, "❌ 卡密回收失败，本次未发放积分且卡密状态未改变，请稍后重试。")
		}
		return
	}

	if len(quotes) == 1 {
		quote := quotes[0]
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 卡密回收成功\n\n类型：%s\n卡密：%s\n获得：%d 积分\n\n该卡密已永久失效。", quote.Name, quote.Preview, awarded))
		return
	}
	telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 批量卡密回收成功\n\n已回收：%d 张\n获得：%d 积分\n\n本批卡密均已永久失效。", len(quotes), awarded))
}

func cashoutItemLabel(err error) string {
	var itemErr *market.CodeCashoutItemError
	if errors.As(err, &itemErr) {
		return fmt.Sprintf("第 %d 张", itemErr.Position)
	}
	return "该"
}
