package activity

import (
	"fmt"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

const arenaPageSize = 10

type arenaPanel struct {
	model.ArenaRound
	players []model.ArenaEntry
	count   int
}

func loadArenaPanel(id uint) (arenaPanel, error) {
	var a arenaPanel
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&a.ArenaRound, id).Error; err != nil {
			return err
		}
		if a.Kind == duel {
			var err error
			a.players, err = arenaEntries(tx, id)
			if err == nil && len(a.players) != 2 {
				return arenaInvalid
			}
			return err
		}
		var n int64
		if err := tx.Model(&model.ArenaEntry{}).Where("round_id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		a.count = int(n)
		if a.Status == arenaClosed {
			return tx.Where("round_id = ?", id).Order("place").Limit(arenaPageSize).Offset(a.Page * arenaPageSize).Find(&a.players).Error
		}
		return nil
	})
	return a, err
}

func (a arenaPanel) button(label, action string) tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardButtonData(label, fmt.Sprintf("arena:%d:%d:%s", a.ID, a.Stage, action))
}
func arenaName(p model.ArenaEntry) string { return textfmt.TelegramNameHTML(p.UserID, p.UserName) }

func (a arenaPanel) render() (string, tgbotapi.InlineKeyboardMarkup) {
	var b strings.Builder
	k := tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{}}
	title := "🎲 天命对决"
	if a.Kind == duel {
		title = "⚔️ 三招定乾坤"
	}
	fmt.Fprintf(&b, "<b>%s · #%d</b>\n\n", title, a.ID)
	until := storage.DailyOperationsLocalTime(a.ExpiresAt).Format("15:04:05")
	switch a.Status {
	case arenaPublishing:
		if a.Kind == duel && len(a.players) == 2 {
			fmt.Fprintf(&b, "%s 邀请 %s 斗法，双方各投入 %d 分。\n", arenaName(a.players[0]), arenaName(a.players[1]), a.Cost)
		}
		b.WriteString("正在准备面板，尚未扣分。")
	case arenaCancelled:
		b.WriteString(a.Reason)
	case arenaPaying:
		b.WriteString("正在结算，请稍候。")
	default:
		if a.Kind == fate {
			a.renderFate(&b, &k, until)
		} else {
			a.renderDuel(&b, &k, until)
		}
	}
	return b.String(), k
}

func (a arenaPanel) renderFate(b *strings.Builder, k *tgbotapi.InlineKeyboardMarkup, until string) {
	total := a.count * a.Cost
	fmt.Fprintf(b, "👥 %d 人参与 · 总投入 %d 分\n", a.count, total)
	if a.Status == arenaOpen {
		b.WriteString("斗师及以上正式账号可参加，每人一次。\n随机掷出 1～100 点，同点随机排序。\n不足 3 人全退，否则 10% 向下取整入天道奖池。\n")
		fee, prizes := fatePrizes(a.count)
		if len(prizes) > 0 {
			fmt.Fprintf(b, "\n🌊 预计入池 %d 分\n", fee)
			for i, v := range prizes {
				fmt.Fprintf(b, "第 %d 名  %d 分  ", i+1, v)
			}
		}
		fmt.Fprintf(b, "\n⏳ 北京时间 %s 开奖", until)
		k.InlineKeyboard = append(k.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(a.button("🎲 参与对决（5积分）", "join")))
		return
	}
	fmt.Fprintf(b, "🌊 天道奖池 +%d 分 · 已派 %d 分\n\n", a.PoolPoints, total-a.PoolPoints)
	for _, p := range a.players {
		fmt.Fprintf(b, "%d. %s  ·  %d 点", p.Place, arenaName(p), p.Score)
		if p.Reward > 0 {
			fmt.Fprintf(b, "  🏆 +%d 分", p.Reward)
		}
		b.WriteByte('\n')
	}
	pages := (a.count + arenaPageSize - 1) / arenaPageSize
	if pages > 1 {
		fmt.Fprintf(b, "\n第 %d / %d 页", a.Page+1, pages)
	}
	row := []tgbotapi.InlineKeyboardButton{}
	if a.Page > 0 {
		row = append(row, a.button("上一页", fmt.Sprintf("page%d", a.Page-1)))
	}
	row = append(row, a.button("📜 我的结果", "result"))
	if a.Page+1 < pages {
		row = append(row, a.button("下一页", fmt.Sprintf("page%d", a.Page+1)))
	}
	k.InlineKeyboard = append(k.InlineKeyboard, row)
}

func (a arenaPanel) renderDuel(b *strings.Builder, k *tgbotapi.InlineKeyboardMarkup, until string) {
	x, y := a.players[0], a.players[1]
	cost := a.Cost
	fee := cost * 2 / 10
	fmt.Fprintf(b, "🔴 %s  对阵  🔵 %s\n双方各投入 %d 分，胜者到账 %d 分，天道奖池 +%d 分。\n\n", arenaName(x), arenaName(y), cost, 2*cost-fee, fee)
	switch a.Status {
	case arenaOpen:
		fmt.Fprintf(b, "请蓝方应战，接受后双方同时扣分。\n各持 100 点斗气，秘密分给三招，逐招比大小，胜招多者赢。每轮限时 60 秒，超时自动补齐。平局免费加赛，三轮平局随机决胜。\n\n⏳ 北京时间 %s 前应战", until)
		k.InlineKeyboard = append(k.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(a.button(fmt.Sprintf("⚔️ 应战（%d积分）", cost), "accept"), a.button("拒绝", "decline")))
	case arenaPlaying:
		if a.Reason != "" {
			fmt.Fprintln(b, a.Reason)
		}
		fmt.Fprintf(b, "第 %d 轮 · 北京时间 %s 截止\n", a.Stage, until)
		for i, p := range a.players {
			status := "布招中"
			if p.Confirmed {
				status = "已锁定"
			}
			fmt.Fprintf(b, "%s %s  ", []string{"🔴", "🔵"}[i], status)
		}
		b.WriteString("\n\n依次点选前两招，剩余斗气自动分给第三招。点击「确认出招」锁定。仅自己可见。超时保留已选数字，随机补齐后自动出招。")
		for i := 0; i <= 10; i += 4 {
			row := []tgbotapi.InlineKeyboardButton{}
			for j := i; j < min(i+4, 11); j++ {
				n := strconv.Itoa(j * 10)
				row = append(row, a.button(n, n))
			}
			k.InlineKeyboard = append(k.InlineKeyboard, row)
		}
		k.InlineKeyboard = append(k.InlineKeyboard,
			tgbotapi.NewInlineKeyboardRow(a.button("重置", "reset"), a.button("查看布招", "view"), a.button("随机布招", "random")),
			tgbotapi.NewInlineKeyboardRow(a.button("✅ 确认出招", "confirm")))
	case arenaClosed:
		m, n := moves(x), moves(y)
		fmt.Fprintf(b, "第 %d 轮 · 🔴 %d 比 %d 🔵\n", a.Stage, x.Score, y.Score)
		for i := range m {
			result := "平"
			if m[i] > n[i] {
				result = "红胜"
			} else if m[i] < n[i] {
				result = "蓝胜"
			}
			fmt.Fprintf(b, "第 %d 招  ·  %d 对 %d  ·  %s\n", i+1, m[i], n[i], result)
		}
		if x.Auto || y.Auto {
			b.WriteString("本轮有超时自动出招。\n")
		}
		if a.Reason != "" {
			fmt.Fprintln(b, a.Reason)
		}
		winner := x
		if y.Reward > 0 {
			winner = y
		}
		fmt.Fprintf(b, "\n🏆 %s 获胜，净赚 %d 分。", arenaName(winner), winner.Reward-cost)
		k.InlineKeyboard = append(k.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(a.button(fmt.Sprintf("再战一局（各%d积分）", cost), "again")))
	}
}
