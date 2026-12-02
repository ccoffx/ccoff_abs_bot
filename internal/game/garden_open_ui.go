package game

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const gardenOpenQuoteKey = "garden_open_quote"

func LeaveGardenOpenFlow(userID int64) {
	if value, ok := telegram.UserSessions.Load(userID); ok {
		session := value.(*telegram.SessionState)
		if session.GetTemp(gardenOpenQuoteKey) != "" {
			session.SetTemp(gardenOpenQuoteKey, "")
		}
	}
}

func gardenOpenQuoteKeyFor(messageID int, callback string) string {
	return fmt.Sprintf("%d:%s", messageID, callback)
}

func handleGardenOpenCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, parts []string, userID int64, messageID int) {
	refresh := func(notice, receipt string) {
		telegram.AnswerCallback(bot, cb.ID, notice)
		text, markup := renderGardenFields(userID)
		editGardenScreen(bot, userID, messageID, receipt+text, markup)
	}
	confirm := parts[1] == "openconfirm"
	if (!confirm && len(parts) != 4) || (confirm && len(parts) != 6) {
		refresh("开垦报价已失效，请使用刷新后的按钮。", "")
		return
	}
	plotNo, plotErr := strconv.Atoi(parts[2])
	cost, costErr := strconv.Atoi(parts[3])
	if plotErr != nil || costErr != nil || plotNo < 2 || plotNo > gardenMaxPlots || gardenPlotCosts[plotNo] != cost {
		refresh("开垦报价已失效，请使用刷新后的按钮。", "")
		return
	}
	if confirm {
		expiresAt, err := strconv.ParseInt(parts[4], 10, 64)
		value, exists := telegram.UserSessions.Load(userID)
		if err != nil || time.Now().Unix() >= expiresAt || !exists || value.(*telegram.SessionState).GetTemp(gardenOpenQuoteKey) != gardenOpenQuoteKeyFor(messageID, cb.Data) {
			refresh("开垦确认已处理、取消或失效，本次未扣费。", "")
			return
		}
		LeaveGardenOpenFlow(userID)
		if err := gardenOpenNextPlot(userID, plotNo, cost); err != nil {
			if errors.Is(err, errGardenPlotQuoteStale) {
				refresh("灵田已变化，本次未扣费。", "")
			} else {
				refresh(GardenActionErrorText(err), "")
			}
			return
		}
		refresh("灵田开垦成功", fmt.Sprintf("✅ 已开垦第 %d 块灵田，花费 `%d` 积分。\n\n", plotNo, cost))
		return
	}
	plots, err := gardenUserPlotsWithError(userID)
	if err != nil || len(plots)+1 != plotNo {
		refresh("灵田状态已变化或暂不可读，请查看刷新后的面板。", "")
		return
	}
	telegram.AnswerCallback(bot, cb.ID, "请确认开垦")
	text := fmt.Sprintf("🌾 **【确认开垦】**\n\n开垦第 `%d` 块灵田需花费 `%d` 积分。\n确认后扣费，开垦完成即可种植。", plotNo, cost)
	callback := fmt.Sprintf("garden:openconfirm:%d:%d:%d:%s", plotNo, cost, time.Now().Add(15*time.Minute).Unix(), security.GenerateRandomCode(16))
	markup := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("确认 · %d 积分", cost), callback),
		tgbotapi.NewInlineKeyboardButtonData("取消 · 返回灵田", "garden:fields"),
	))
	if err := tryEditGardenScreen(bot, userID, messageID, text, markup); err != nil {
		telegram.SendPlainText(bot, userID, "暂时无法打开确认卡，未扣费。请刷新灵田后重试。")
		return
	}
	telegram.GetSession(userID).SetTemp(gardenOpenQuoteKey, gardenOpenQuoteKeyFor(messageID, callback))
}
