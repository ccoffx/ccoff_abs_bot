package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

const fireCallbackPrefix = "sf:"
const fireLoadoutStep = "SPIRIT_FIRE_LOADOUT"
const firePageSize = 6

var fireCardQuoteActions = []string{"seek", "scroll_buy", "scroll_merge", "learn", "cashout", "release"}

func CancelPendingSpiritFireCards(user int64, now time.Time) (int64, error) {
	return spiritfire.CancelPendingQuotes(storage.DB, user, fireCardQuoteActions, now)
}

func fireButton(label, action string) tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardButtonData(label, fireCallbackPrefix+action)
}

func fireRow(buttons ...tgbotapi.InlineKeyboardButton) []tgbotapi.InlineKeyboardButton {
	return buttons
}

func fireKeyboard(rows ...[]tgbotapi.InlineKeyboardButton) tgbotapi.InlineKeyboardMarkup {
	return telegram.NewInlineKeyboardMarkup(rows...)
}

func fireAssetQuoteText(quote model.SpiritFireQuote, name string) string {
	var detail string
	switch quote.Action {
	case "learn":
		detail = "确认掌控 · " + fireCost(quote.Points, quote.Scrolls) + "\n掌控后请另选明日搭配。"
		if quote.Points == 0 {
			detail += "\n每个 Telegram 账号仅免费一次。"
		}
		detail += "\n失去异火后掌控失效，费用不退。"
	case "cashout":
		detail = fmt.Sprintf("回收可得 %s 积分。\n%s", textfmt.Number(quote.Points), fireLossWarning)
	case "release":
		detail = "无偿放弃，不返还积分。\n" + fireLossWarning
	}
	return fmt.Sprintf("🔥 <b>%s</b>\n\n%s\n\n15 分钟内有效。", html.EscapeString(name), detail)
}

func fireQuoteKeyboard(quote model.SpiritFireQuote) tgbotapi.InlineKeyboardMarkup {
	return fireKeyboard(fireRow(fireButton("确认", "confirm:"+quote.ID), fireButton("取消", "cancel:"+quote.ID)))
}

func renderFireCard(user int64, view string, arg int, now time.Time) (string, tgbotapi.InlineKeyboardMarkup, error) {
	switch view {
	case "seek":
		return spiritFireSeekingPanel(user, now)
	case "home":
		text, err := spiritFirePanel(user, now)
		if err == nil {
			if freshness := CachedListeningFreshness(user); freshness.Notice != "" {
				text += "\n" + html.EscapeString(freshness.Notice)
			}
		}
		return text, fireKeyboard(
			fireRow(fireButton("我的收藏", "collection:0"), fireButton("调整搭配", "loadout")),
			fireRow(fireButton("异火图鉴", "catalog:0"), fireButton("异火寻缘", "seek"))), err
	case "rules":
		text := fmt.Sprintf("📜 <b>寻缘 · 玩法说明</b>\n\n<b>获得什么</b>\n每次必得 1 张残页，另有独立的 %d%% 概率得 1 本古卷、%d%% 概率得一朵未认主异火，可同时获得。池内异火等概率、全服唯一，帝炎不参与。\n\n<b>次数与积分</b>\n每次 %d 积分，每日最多 %d 次，北京时间 00:00 重置。确认时需备足整笔费用；奖池中途耗尽只计实际执行次数。无异火保底，不自动续抽。\n\n<b>焚诀古卷</b>\n%d 积分可购 1 本，或用 %d 张残页合成 1 本，不占寻缘额度。古卷和残页均绑定。\n\n<b>参与资格</b>\n有效且未暂停的斗师及以上正式听书账号。", spiritfire.SeekingScrollChance, spiritfire.SeekingFireChance, spiritfire.SeekingCost, spiritfire.SeekingDailyLimit, spiritfire.ScrollBuyCost, spiritfire.FragmentsPerScroll)
		return text, fireKeyboard(fireRow(fireButton("返回寻缘", "seek"), fireButton("异火图鉴", "catalog:0"))), nil
	case "scrolls":
		return fmt.Sprintf("📖 <b>焚诀古卷</b>\n\n每本 %d 积分，绑定且不可交易或回收。", spiritfire.ScrollBuyCost), fireKeyboard(
			fireRow(fireButton(fmt.Sprintf("购 1 本 · %d 积分", spiritfire.ScrollBuyCost), "buy:1"), fireButton(fmt.Sprintf("购 10 本 · %d 积分", 10*spiritfire.ScrollBuyCost), "buy:10")),
			fireRow(fireButton("返回寻缘", "seek"))), nil
	case "collection", "catalog":
		return fireCollectionCard(user, view, arg, now)
	case "own", "dex":
		return fireDetailCard(user, view, uint(arg), now)
	}
	return "", fireKeyboard(), spiritfire.ErrChanged
}

const fireLossWarning = "失去异火后掌控失效，重新获得需再次掌控。\n今日加成不变，明日移出搭配。"

func fireCost(points, scrolls int) string {
	if points == 0 {
		return "首次免费"
	}
	if scrolls == 0 {
		return textfmt.Number(points) + " 积分 · 免古卷"
	}
	return fmt.Sprintf("%s 积分 + %d 本古卷", textfmt.Number(points), scrolls)
}

type fireUsage struct {
	today, tomorrow         []uint
	todayRate, tomorrowRate float64
	plan                    spiritfire.MasteryPlan
	wallet                  model.SpiritFireWallet
	points                  int
}

func (u fireUsage) price() string {
	cost := "下次掌控 · " + fireCost(u.plan.Points, u.plan.Scrolls)
	if u.plan.Points == 0 {
		return cost + "（仅一次）"
	}
	var missing []string
	if u.points < u.plan.Points {
		missing = append(missing, textfmt.Number(u.plan.Points-u.points)+" 积分")
	}
	if u.wallet.Scrolls < u.plan.Scrolls {
		missing = append(missing, fmt.Sprintf("%d 本古卷", u.plan.Scrolls-u.wallet.Scrolls))
	}
	if len(missing) > 0 {
		return cost + "\n还差 " + strings.Join(missing, "、")
	}
	if u.plan.Scrolls == 0 {
		return cost + "\n积分充足"
	}
	return cost + "\n积分和古卷充足"
}

func fireRateChange(today, next float64) string {
	if today == next {
		return "不变"
	}
	// Rates are in whole or fractional percentage points, not relative gains.
	return fmt.Sprintf("%+.1f 个百分点", next-today)
}

func (u fireUsage) preview() string {
	return fmt.Sprintf("今日 +%g%% → 明日 +%g%% · %s", u.todayRate, u.tomorrowRate, fireRateChange(u.todayRate, u.tomorrowRate))
}

// Read snapshots and scheduled rules without freezing an unsettled day.
func readFireUsage(tx *gorm.DB, user int64, now time.Time) (fireUsage, error) {
	var u fireUsage
	var err error
	u.today, u.todayRate, err = spiritfire.PreviewDay(tx, user, spiritfire.Day(now))
	if err != nil {
		return u, err
	}
	u.tomorrow, err = spiritfire.LoadoutAt(tx, user, spiritfire.Tomorrow(now))
	if err != nil {
		return u, err
	}
	u.tomorrowRate, err = spiritfire.PreviewRate(tx, u.tomorrow, spiritfire.Tomorrow(now))
	if err != nil {
		return u, err
	}
	u.plan, err = spiritfire.MasteryPlanFor(tx, user)
	if err != nil {
		return u, err
	}
	if err = tx.Where("user_id = ?", user).Find(&u.wallet).Error; err != nil {
		return u, err
	}
	err = tx.Model(&model.User{}).Where("telegram_id = ?", user).Select("points").Scan(&u.points).Error
	return u, err
}

func (u fireUsage) status(id uint) string {
	today, next := slices.Contains(u.today, id), slices.Contains(u.tomorrow, id)
	switch {
	case today && next:
		return "今日生效"
	case today:
		return "明日停用"
	case next:
		return "明日启用"
	default:
		return "未启用"
	}
}

func fireMode(ids []uint, id uint) string {
	if !slices.Contains(ids, id) {
		return "未启用"
	}
	if len(ids) > 1 {
		return "多火融合"
	}
	return "单火启用"
}

func fireCollectionCard(user int64, view string, page int, now time.Time) (string, tgbotapi.InlineKeyboardMarkup, error) {
	var fires []model.SpiritFire
	var usage fireUsage
	query := storage.DB.Order("rank")
	label, target := "异火图鉴", "dex"
	if view == "collection" {
		label, target = "我的收藏", "own"
		query = query.Where("owner_id = ?", user)
		var err error
		usage, err = readFireUsage(storage.DB, user, now)
		if err != nil {
			return "", fireKeyboard(), err
		}
	}
	if err := query.Find(&fires).Error; err != nil {
		return "", fireKeyboard(), err
	}
	pages := max(1, (len(fires)+firePageSize-1)/firePageSize)
	page = min(max(0, page), pages-1)
	text := fmt.Sprintf("🔥 <b>%s</b>\n\n共 %d 种 · 第 %d / %d 页", label, len(fires), page+1, pages)
	if len(fires) == 0 {
		text += "\n" + usage.preview() + "\n\n" + usage.price() + "\n尚未持有异火，去寻缘试试吧。"
	} else if view == "collection" {
		text += fmt.Sprintf(" · 已掌控 %d 种\n%s\n\n%s\n🔒 先掌控，再启用。点异火查看详情。", len(usage.plan.IDs), usage.preview(), usage.price())
	} else {
		text += "\n点选异火查看详情。"
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	for _, fire := range fires[page*firePageSize : min(len(fires), (page+1)*firePageSize)] {
		button := fmt.Sprintf("%s阶 · %s", spiritfire.GradeName(fire.Grade), fire.Name)
		if view == "collection" {
			button += " · " + usage.status(fire.ID)
			if slices.Contains(usage.plan.IDs, fire.ID) {
				button += " · 已掌控"
			} else {
				button += " · 🔒未掌控"
			}
			if fire.ListingID != 0 {
				button += " · 在售"
			}
		} else {
			button = fmt.Sprintf("%02d · %s", fire.Rank, button)
		}
		rows = append(rows, fireRow(fireButton(button, fmt.Sprintf("%s:%d", target, fire.ID))))
	}
	var pagesRow []tgbotapi.InlineKeyboardButton
	if page > 0 {
		pagesRow = append(pagesRow, fireButton("‹ 上一页", fmt.Sprintf("%s:%d", view, page-1)))
	}
	if page+1 < pages {
		pagesRow = append(pagesRow, fireButton("下一页 ›", fmt.Sprintf("%s:%d", view, page+1)))
	}
	if len(pagesRow) > 0 {
		rows = append(rows, pagesRow)
	}
	return text, fireKeyboard(append(rows, fireRow(fireButton("我的异火", "home"), fireButton("异火寻缘", "seek")))...), nil
}

func fireDetailCard(user int64, view string, id uint, now time.Time) (string, tgbotapi.InlineKeyboardMarkup, error) {
	if id == 0 {
		return "", fireKeyboard(), spiritfire.ErrChanged
	}
	var fire model.SpiritFire
	if err := storage.DB.First(&fire, id).Error; err != nil {
		return "", fireKeyboard(), err
	}
	rules, err := spiritfire.RulesAt(storage.DB, spiritfire.Day(now))
	if err != nil {
		return "", fireKeyboard(), err
	}
	text := fmt.Sprintf("🔥 <b>%s</b>\n\n%s阶 · 单火加成 +%d%%\n异火编号：<code>%d</code>", html.EscapeString(fire.Name), spiritfire.GradeName(fire.Grade), rules.Percents[fire.Grade], fire.ID)
	if view == "dex" || fire.OwnerID != user || fire.Rank <= 1 {
		if view == "own" {
			text += "\n\n此异火当前不在你的收藏中。"
		}
		if fire.Rank <= 1 {
			text += "\n\n帝炎不进入寻缘奖池。"
		} else {
			text += "\n\n全服唯一。可由寻缘、世界 Boss、高阶宗门秘境、群内寻宝等玩法产出；具体以对应玩法规则为准。"
		}
		back := fireButton("返回图鉴", fmt.Sprintf("catalog:%d", (fire.Rank-1)/firePageSize))
		if view == "own" {
			back = fireButton("我的收藏", "collection:0")
		}
		return text, fireKeyboard(fireRow(back, fireButton("异火寻缘", "seek"))), nil
	}
	usage, err := readFireUsage(storage.DB, user, now)
	if err != nil {
		return "", fireKeyboard(), err
	}
	mastered := slices.Contains(usage.plan.IDs, id)
	status := "🔒 未掌控"
	if mastered {
		status = "已掌控"
	}
	text += " · " + status + "\n\n今日 · " + fireMode(usage.today, id) + "\n明日 · " + fireMode(usage.tomorrow, id) + "\n" + usage.preview()
	var rows [][]tgbotapi.InlineKeyboardButton
	if fire.ListingID != 0 {
		text += fmt.Sprintf("\n\n已上架 · 商品 <code>%d</code>\n挂牌不改变掌控状态，成交后掌控失效。", fire.ListingID)
		rows = append(rows, fireRow(tgbotapi.NewInlineKeyboardButtonData("下架", fmt.Sprintf("fl:delist:%d:%d", id, fire.ListingID))))
	} else {
		text += "\n\n未上架"
		action := fireButton("掌控此火", fmt.Sprintf("learn:%d", id))
		if mastered {
			text += "\n仅启用此火会替换明日搭配。\n卖出、回收或放弃后掌控失效，费用不退。"
			action = fireButton("仅启用此火", fmt.Sprintf("equip:%d", id))
		} else {
			text += "\n" + usage.price() + "\n掌控后可单独启用或参与融合。"
		}
		rows = append(rows, fireRow(action, tgbotapi.NewInlineKeyboardButtonData("上架", fmt.Sprintf("fl:start:%d", id))),
			fireRow(fireButton("回收", fmt.Sprintf("cashout:%d", id)), fireButton("放弃", fmt.Sprintf("release:%d", id))))
	}
	return text, fireKeyboard(append(rows, fireRow(fireButton("我的收藏", "collection:0"), fireButton("调整搭配", "loadout")))...), nil
}

func ShowOwnedSpiritFireCard(bot *tgbotapi.BotAPI, user int64, message int, id uint, notice string, now time.Time) {
	text, keys, err := fireDetailCard(user, "own", id, now)
	if err != nil {
		text, keys = "请重新打开我的收藏查看。", fireKeyboard(fireRow(fireButton("我的异火", "home")))
	}
	if notice != "" {
		text = html.EscapeString(notice) + "\n\n" + text
	}
	if _, err := telegram.ShowHTMLCard(bot, user, message, text, keys); err != nil {
		log.Printf("更新异火详情失败: user=%d err=%s", user, textfmt.FormatTelegramSendError(err))
		if notice != "" {
			notice += "\n\n"
		}
		telegram.SendPlainText(bot, user, notice+"详情卡暂时无法更新，请打开「我的异火」查看。")
	}
}

func fireSeekQuote(user int64, action string, count int, now time.Time) (model.SpiritFireQuote, error) {
	status, err := readFireSeekingStatus(user, now)
	if err != nil {
		return model.SpiritFireQuote{}, err
	}
	if !status.eligible {
		return model.SpiritFireQuote{}, spiritfire.ErrIneligible
	}
	switch action {
	case "seek":
		if count <= status.drawsLeft && status.unowned > 0 && status.points < count*spiritfire.SeekingCost {
			return model.SpiritFireQuote{}, storage.ErrPointsNotEnough
		}
	case "scroll_buy":
		if status.points < count*spiritfire.ScrollBuyCost {
			return model.SpiritFireQuote{}, storage.ErrPointsNotEnough
		}
	case "scroll_merge":
		if status.wallet.Fragments < spiritfire.FragmentsPerScroll {
			return model.SpiritFireQuote{}, fmt.Errorf("焚诀残页不足 %d 张", spiritfire.FragmentsPerScroll)
		}
	}
	return spiritfire.SeekingQuote(storage.DB, user, action, count, now)
}

func HandleSpiritFireCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if !strings.HasPrefix(cb.Data, fireCallbackPrefix) {
		return false
	}
	if cb.From == nil || cb.Message == nil || cb.Message.Chat == nil || !cb.Message.Chat.IsPrivate() || cb.Message.Chat.ID != cb.From.ID {
		telegram.AnswerCallback(bot, cb.ID, "异火操作请在本人私聊中进行。")
		return true
	}
	telegram.AnswerCallback(bot, cb.ID, "")
	user, message, now := cb.From.ID, cb.Message.MessageID, time.Now()
	action, value, _ := strings.Cut(strings.TrimPrefix(cb.Data, fireCallbackPrefix), ":")
	arg, parseErr := strconv.ParseUint(value, 10, 32)
	session := telegram.GetSession(user)
	if action != "draft" {
		LeaveSpiritFireLoadout(user)
	}
	show := func(text string, keys tgbotapi.InlineKeyboardMarkup) {
		if _, err := telegram.ShowHTMLCard(bot, user, message, text, keys); err != nil {
			log.Printf("更新异火卡片失败: user=%d err=%s", user, textfmt.FormatTelegramSendError(err))
			telegram.SendPlainText(bot, user, "异火卡片暂时无法更新。若已确认操作，请先打开「我的异火」或「异火寻缘」核对结果，避免重复提交。")
		}
	}
	showView := func(view string, arg int, notice string) {
		text, keys, err := renderFireCard(user, view, arg, now)
		if err != nil {
			text = "⚠️ " + html.EscapeString(textfmt.FormatPlainError(err))
			if notice != "" {
				text = html.EscapeString(notice) + "\n\n" + text
			}
			show(text, fireKeyboard(fireRow(fireButton("我的异火", "home"), fireButton("异火寻缘", "seek"))))
			return
		}
		if notice != "" {
			text = html.EscapeString(notice) + "\n\n" + text
		}
		show(text, keys)
	}
	failed := func(view string, arg int, err error) {
		showView(view, arg, "⚠️ "+textfmt.FormatPlainError(err))
	}
	switch action {
	case "home", "seek", "rules", "scrolls":
		showView(action, 0, "")
	case "collection", "catalog", "own", "dex":
		if parseErr == nil {
			showView(action, int(arg), "")
		}
	case "draw", "buy", "merge":
		quoteAction := map[string]string{"draw": "seek", "buy": "scroll_buy", "merge": "scroll_merge"}[action]
		if action == "merge" {
			arg, parseErr = 1, nil
		}
		if parseErr != nil || arg < 1 || arg > spiritfire.SeekingDailyLimit || (action == "buy" && arg != 1 && arg != 10) {
			return true
		}
		quote, err := fireSeekQuote(user, quoteAction, int(arg), now)
		if err != nil {
			failed("seek", 0, err)
		} else {
			show(seekingQuoteText(quote), fireQuoteKeyboard(quote))
		}
	case "learn", "cashout", "release", "equip":
		if parseErr != nil || arg == 0 {
			return true
		}
		if action == "equip" {
			err := spiritfire.Equip(storage.DB, user, []uint{uint(arg)}, now)
			if err != nil {
				failed("own", int(arg), err)
			} else {
				showView("home", 0, "✅ 已保存单火搭配，北京时间次日生效。")
			}
			return true
		}
		fire, err := spiritfire.Owned(storage.DB, user, uint(arg))
		if err != nil {
			failed("own", int(arg), err)
			return true
		}
		quote, err := spiritfire.Quote(storage.DB, user, fire.ID, action, now)
		if err != nil {
			failed("own", int(arg), err)
		} else {
			show(fireAssetQuoteText(quote, fire.Name), fireQuoteKeyboard(quote))
		}
	case "confirm", "cancel":
		var quote model.SpiritFireQuote
		err := storage.DB.Where("id = ? AND user_id = ? AND action IN ?", value, user, fireCardQuoteActions).First(&quote).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				err = errors.New("确认单已取消或不可用，请重新操作。")
			}
			failed("seek", 0, err)
			return true
		}
		view := "seek"
		if quote.FireID != 0 {
			view = "own"
		}
		if action == "cancel" && !quote.Done {
			if err := spiritfire.CancelQuote(storage.DB, user, quote.ID, quote.Action); err != nil {
				failed(view, int(quote.FireID), err)
			} else {
				showView(view, int(quote.FireID), "已取消操作。")
			}
			return true
		}
		if err := spiritfire.Confirm(storage.DB, user, quote.ID, now); err != nil {
			failed(view, int(quote.FireID), err)
			return true
		}
		if view == "own" {
			if quote.Done {
				showView(view, int(quote.FireID), "此确认单已处理，请以当前收藏为准。")
			} else if quote.Action == "learn" {
				showView(view, int(quote.FireID), "✅ 已掌控此异火，请选择明日搭配。")
			} else if quote.Action == "cashout" {
				showView("home", 0, fmt.Sprintf("✅ 异火已回收，到账 %d 积分。", quote.Points))
			} else {
				showView("home", 0, "✅ 已放弃异火，重新获得后需再次掌控。")
			}
			return true
		}
		showSeekingResult(user, quote.ID, now, show)
	case "loadout", "draft":
		handleFireLoadoutCallback(bot, user, message, action, value, now, session, showView)
	}
	return true
}

func showSeekingResult(user int64, key string, now time.Time, show func(string, tgbotapi.InlineKeyboardMarkup)) {
	var quote model.SpiritFireQuote
	keys := fireKeyboard(fireRow(fireButton("继续寻缘", "seek"), fireButton("我的异火", "home")))
	if err := storage.DB.Where("id = ? AND user_id = ?", key, user).First(&quote).Error; err != nil {
		show("✅ 操作已完成；回执暂不可读，请打开面板核对资产。", keys)
		return
	}
	text, fires, err := formatSeekingReceipt(quote, true)
	if err != nil {
		show("✅ 操作已完成；回执暂不可读，请打开面板核对资产。", keys)
		return
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	if status, err := readFireSeekingStatus(user, now); err == nil {
		text += fmt.Sprintf("\n\n<b>当前库存</b>\n积分：%d · 古卷：%d 本 · 残页：%d 张\n今日剩余：%d / %d 次", status.points, status.wallet.Scrolls, status.wallet.Fragments, status.drawsLeft, spiritfire.SeekingDailyLimit)
		_, currentKeys := renderFireSeekingStatus(status)
		for _, row := range currentKeys.InlineKeyboard {
			if len(row) == 1 && row[0].CallbackData != nil && strings.HasPrefix(*row[0].CallbackData, "sf:draw:") {
				rows = append(rows, row)
			}
		}
	}
	for _, fire := range fires {
		rows = append(rows, fireRow(fireButton("查看 · "+fire.Name, fmt.Sprintf("own:%d", fire.ID))))
	}
	show(text, fireKeyboard(append(rows, keys.InlineKeyboard...)...))
}

type fireLoadoutDraft struct {
	Token   string
	Message int
	Expires time.Time
	Day     string
	IDs     []uint
}

func LeaveSpiritFireLoadout(user int64) {
	if value, ok := telegram.UserSessions.Load(user); ok {
		session := value.(*telegram.SessionState)
		if session.GetStep() == fireLoadoutStep {
			session.SetStep("IDLE")
		}
	}
}

func handleFireLoadoutCallback(bot *tgbotapi.BotAPI, user int64, message int, action, value string, now time.Time, session *telegram.SessionState, showView func(string, int, string)) {
	var draft fireLoadoutDraft
	notice := ""
	if action == "loadout" {
		ids, err := spiritfire.LoadoutAt(storage.DB, user, spiritfire.Tomorrow(now))
		if err != nil {
			showView("home", 0, "⚠️ "+textfmt.FormatPlainError(err))
			return
		}
		draft = fireLoadoutDraft{Token: security.GenerateRandomCode(12), Message: message, Expires: now.Add(15 * time.Minute), Day: spiritfire.Tomorrow(now), IDs: ids}
	} else {
		token, operation, _ := strings.Cut(value, ":")
		if session.GetStep() != fireLoadoutStep || json.Unmarshal([]byte(session.GetTemp("fire_draft")), &draft) != nil || draft.Token != token || draft.Message != message || !now.Before(draft.Expires) || draft.Day != spiritfire.Tomorrow(now) {
			showView("home", 0, "⚠️ 此搭配草稿已失效，请重新打开调整搭配。")
			return
		}
		switch operation {
		case "save":
			if err := spiritfire.EquipForDay(storage.DB, user, draft.IDs, draft.Day, now); err != nil {
				notice = "⚠️ " + textfmt.FormatPlainError(err)
			} else {
				session.SetStep("IDLE")
				showView("home", 0, "✅ 搭配已保存，北京时间次日生效。")
				return
			}
		case "clear":
			draft.IDs = []uint{}
		default:
			change, raw, _ := strings.Cut(operation, ":")
			id, err := strconv.ParseUint(raw, 10, 32)
			if err != nil || id == 0 {
				return
			}
			if change == "add" && !slices.Contains(draft.IDs, uint(id)) {
				if _, err := spiritfire.Owned(storage.DB, user, uint(id)); err == nil {
					draft.IDs = append(draft.IDs, uint(id))
				}
			} else if change == "drop" {
				draft.IDs = slices.DeleteFunc(draft.IDs, func(selected uint) bool { return selected == uint(id) })
			}
		}
	}
	var fires []model.SpiritFire
	if err := storage.DB.Where("owner_id = ? AND listing_id = 0 AND rank > 1", user).Order("rank").Find(&fires).Error; err != nil {
		showView("home", 0, "⚠️ "+textfmt.FormatPlainError(err))
		return
	}
	usage, err := readFireUsage(storage.DB, user, now)
	if err != nil {
		showView("home", 0, "⚠️ "+textfmt.FormatPlainError(err))
		return
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	draftAction := "draft:" + draft.Token + ":"
	available := make(map[uint]bool, len(fires))
	for _, fire := range fires {
		if !slices.Contains(usage.plan.IDs, fire.ID) {
			rows = append(rows, fireRow(fireButton("🔒 "+fire.Name+" · 去掌控", fmt.Sprintf("own:%d", fire.ID))))
			continue
		}
		available[fire.ID] = true
		label, operation := "◻️ "+fire.Name, "add"
		if slices.Contains(draft.IDs, fire.ID) {
			label, operation = "✅ "+fire.Name, "drop"
		}
		rows = append(rows, fireRow(fireButton(label, fmt.Sprintf("%s%s:%d", draftAction, operation, fire.ID))))
	}
	before := len(draft.IDs)
	draft.IDs = slices.DeleteFunc(draft.IDs, func(id uint) bool { return !available[id] })
	if len(draft.IDs) != before {
		notice = "⚠️ 已从草稿移除不再可用的异火，请重新核对后保存。"
	}
	rate, err := spiritfire.PreviewRate(storage.DB, draft.IDs, draft.Day)
	if err != nil {
		showView("home", 0, "⚠️ "+textfmt.FormatPlainError(err))
		return
	}
	text := fmt.Sprintf("🔥 <b>调整明日搭配</b> · 已选 %d 种\n%s 生效（北京时间）\n\n今日 +%g%% · 明日已保存 +%g%%\n<b>草稿 +%g%%</b> · 较今日%s\n\n单火全额，多火按总和的 %d%% 生效。\n仅可选择已掌控的异火，清空后也需保存。", len(draft.IDs), draft.Day, usage.todayRate, usage.tomorrowRate, rate, fireRateChange(usage.todayRate, rate), spiritfire.FusionEfficiencyPercent)
	text += "\n\n" + usage.price()
	if len(available) < len(fires) {
		text += "\n🔒 点按查看掌控详情，未保存的选择将丢失。"
	}
	if notice != "" {
		text += "\n\n" + html.EscapeString(notice)
	}
	rows = append(rows, fireRow(fireButton("保存搭配", draftAction+"save"), fireButton("清空选择", draftAction+"clear")), fireRow(fireButton("取消 · 返回", "home")))
	id, err := telegram.ShowHTMLCard(bot, user, message, text, fireKeyboard(rows...))
	if err == nil {
		draft.Message = id
		session.SetTemp("fire_draft", spiritfire.Encode(draft))
		session.SetStep(fireLoadoutStep)
	} else {
		log.Printf("更新异火搭配卡片失败: user=%d err=%s", user, textfmt.FormatTelegramSendError(err))
		telegram.SendPlainText(bot, user, "搭配卡暂时无法更新，本次未保存搭配，请重试。")
	}
}
