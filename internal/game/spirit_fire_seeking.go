package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

type fireSeekingStatus struct {
	unowned, total    int64
	drawsLeft, points int
	wallet            model.SpiritFireWallet
	eligible          bool
}

func readFireSeekingStatus(user int64, now time.Time) (fireSeekingStatus, error) {
	var status fireSeekingStatus
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.SpiritFire{}).Where("owner_id = 0 AND listing_id = 0 AND rank > 1").Count(&status.unowned).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.SpiritFire{}).Where("rank > 1").Count(&status.total).Error; err != nil {
			return err
		}
		var err error
		status.drawsLeft, err = spiritfire.SeekingRemaining(tx, user, now)
		if err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", user).First(&status.wallet).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		status.eligible, err = spiritfire.Eligible(tx, user, now)
		if err != nil {
			return err
		}
		return tx.Model(&model.User{}).Select("points").Where("telegram_id = ?", user).Scan(&status.points).Error
	})
	return status, err
}

func spiritFireSeekingPanel(user int64, now time.Time) (string, tgbotapi.InlineKeyboardMarkup, error) {
	status, err := readFireSeekingStatus(user, now)
	if err != nil {
		return "", tgbotapi.InlineKeyboardMarkup{}, err
	}
	text, markup := renderFireSeekingStatus(status)
	return text, markup, nil
}

func renderFireSeekingStatus(status fireSeekingStatus) (string, tgbotapi.InlineKeyboardMarkup) {
	text := fmt.Sprintf("✨ <b>异火寻缘</b>\n\n<b>今日寻缘</b>\n剩余次数：%d / %d\n未认主异火：%d / %d\n\n<b>我的库存</b>\n积分：%d\n焚诀古卷：%d 本 · 残页：%d 张", status.drawsLeft, spiritfire.SeekingDailyLimit, status.unowned, status.total, status.points, status.wallet.Scrolls, status.wallet.Fragments)
	rows := [][]tgbotapi.InlineKeyboardButton{}
	if status.unowned == 0 {
		text += "\n\n⏸ 奖池已空，待异火回归天地后恢复寻缘。"
	}
	if status.drawsLeft == 0 {
		text += "\n\n⏸ 今日次数已用完，北京时间 00:00 重置。"
	}
	if !status.eligible {
		text += "\n\n🔒 需有效且未暂停的斗师及以上正式听书账号。"
	} else if status.unowned > 0 && status.drawsLeft > 0 {
		points := max(0, status.points)
		affordable := min(status.drawsLeft, points/spiritfire.SeekingCost)
		switch {
		case affordable == 0:
			text += fmt.Sprintf("\n\n单次寻缘还差 %d 积分。", spiritfire.SeekingCost-points)
		case affordable < status.drawsLeft:
			text += fmt.Sprintf("\n\n当前积分最多可寻缘 %d 次。用完今日剩余次数还差 %d 积分。", affordable, status.drawsLeft*spiritfire.SeekingCost-points)
		}
		drawRow := func(count int) []tgbotapi.InlineKeyboardButton {
			return fireRow(fireButton(fmt.Sprintf("寻缘 %d 次 · %d 积分", count, count*spiritfire.SeekingCost), fmt.Sprintf("draw:%d", count)))
		}
		if affordable > 0 {
			rows = append(rows, drawRow(1))
		}
		if affordable > 1 {
			rows = append(rows, drawRow(affordable))
		}
	}
	rows = append(rows, fireRow(fireButton(fmt.Sprintf("购买古卷 · %d 积分/本", spiritfire.ScrollBuyCost), "scrolls"), fireButton(fmt.Sprintf("%d 残页合卷", spiritfire.FragmentsPerScroll), "merge")), fireRow(fireButton("玩法说明", "rules"), fireButton("我的异火", "home")))
	return text, tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func seekingQuoteText(q model.SpiritFireQuote) string {
	detail := fmt.Sprintf("寻缘 %d 次 · 最多 %d 积分\n需备足总额；奖池耗尽会停止，只扣实际抽数。", q.Quantity, q.Points)
	if q.Action == "scroll_buy" {
		detail = fmt.Sprintf("购买焚诀古卷%d本，消耗%d积分。古卷绑定，不可交易或回收。", q.Quantity, q.Points)
	}
	if q.Action == "scroll_merge" {
		detail = "消耗焚诀残页10张，合成绑定古卷1本，不消耗积分。"
	}
	return fmt.Sprintf("<b>请确认操作</b>\n\n%s\n\n15 分钟内有效。", detail)
}

func seekingReceipt(user int64, key string) (string, error) {
	var q model.SpiritFireQuote
	if err := storage.DB.Where("id = ? AND user_id = ?", key, user).First(&q).Error; err != nil {
		return "", err
	}
	if q.Action != "seek" && q.Action != "scroll_buy" && q.Action != "scroll_merge" {
		return "", nil
	}
	text, _, err := formatSeekingReceipt(q, false)
	if err == nil {
		text += "\n\n发送「异火寻缘」查看库存，或发送「我的异火」管理收藏。"
	}
	return text, err
}

func formatSeekingReceipt(q model.SpiritFireQuote, asHTML bool) (string, []model.SpiritFire, error) {
	var result spiritfire.SeekingResult
	if err := json.Unmarshal([]byte(q.ResultJSON), &result); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	title := "操作已完成"
	switch q.Action {
	case "seek":
		title = "寻缘结果"
	case "scroll_buy":
		title = "古卷购买成功"
	case "scroll_merge":
		title = "古卷合成成功"
	}
	if asHTML {
		title = "<b>" + title + "</b>"
	}
	fmt.Fprintf(&b, "✅ %s\n\n", title)
	if q.Action == "seek" {
		fmt.Fprintf(&b, "实际寻缘：%d / %d 次\n", result.Count, q.Quantity)
	}
	fmt.Fprintf(&b, "消耗积分：%d\n焚诀残页：%+d 张 · 古卷：+%d 本\n", result.Points, result.Fragments, result.Scrolls)
	for _, f := range result.Fires {
		name := f.Name
		if asHTML {
			name = html.EscapeString(name)
		}
		fmt.Fprintf(&b, "🔥 获得异火 #%d %s\n", f.ID, name)
	}
	if q.Action == "seek" && result.Count < q.Quantity {
		b.WriteString("未认主异火已耗尽，其余抽数未执行，未扣积分或额度。\n")
	}
	return strings.TrimSpace(b.String()), result.Fires, nil
}
