package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"sort"
	"strconv"
	"strings"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

// InitializeSpiritFire commits the rule change and reprices the current day's
// applied cultivation before the bot begins serving requests.
func InitializeSpiritFire(db *gorm.DB, now time.Time) error {
	day := spiritfire.Day(now)
	return db.Transaction(func(tx *gorm.DB) error {
		var previous model.SpiritFireState
		err := tx.First(&previous, 1).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := spiritfire.Initialize(tx, now); err != nil {
			return err
		}
		if previous.ID == 0 || (previous.BonusBalanceDay != "" && previous.BonusBalanceDay <= day) {
			return nil
		}
		var users []int64
		if err := tx.Model(&model.DailyListeningStat{}).
			Joins("JOIN cultivations c ON c.user_id = daily_listening_stats.user_id AND c.listening_initialized = ?", true).
			Joins("JOIN users u ON u.telegram_id = daily_listening_stats.user_id AND u.deleted_at IS NULL").
			Where("daily_listening_stats.day_key = ? AND daily_listening_stats.cultivation_applied = ?", day, true).
			Pluck("daily_listening_stats.user_id", &users).Error; err != nil {
			return err
		}
		for _, user := range users {
			if _, err := settleCultivationListeningInTx(tx, user, now, day); err != nil {
				return fmt.Errorf("settle fire balance for user %d: %w", user, err)
			}
		}
		return nil
	})
}

func HandleSpiritFireCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.Chat == nil || msg.From == nil {
		return false
	}
	switch text {
	case telegram.UserMenuSpiritFireText:
		text = "我的异火"
	case telegram.UserMenuSpiritFireSeekingText:
		text = "异火寻缘"
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	cmd := fields[0]
	switch cmd {
	case "异火寻缘", "购买焚诀", "合成焚诀", "异火榜", "异火持有榜", "我的异火", "焚诀", "启用异火", "学习异火", "回收异火", "放弃异火", "确认异火", "查看异火配置", "设置异火配置":
	default:
		return false
	}
	if !msg.Chat.IsPrivate() && cmd != "异火榜" && cmd != "异火持有榜" {
		telegram.SendPlainText(bot, msg.Chat.ID, "异火操作请私聊 Bot 执行。")
		return true
	}
	send := func(s string) {
		r := []rune(s)
		for len(r) > 3000 {
			telegram.SendPlainText(bot, msg.Chat.ID, string(r[:3000]))
			r = r[3000:]
		}
		if len(r) > 0 {
			telegram.SendPlainText(bot, msg.Chat.ID, string(r))
		}
	}
	fail := func(err error) { send("❌ 异火操作未完成：" + textfmt.FormatPlainError(err)) }
	now := time.Now()
	user := msg.From.ID
	if msg.Chat.IsPrivate() {
		LeaveSpiritFireLoadout(user)
	}
	show := func(text string, keys tgbotapi.InlineKeyboardMarkup) {
		if _, err := telegram.ShowHTMLCard(bot, msg.Chat.ID, 0, text, keys); err != nil {
			send("异火卡片发送失败，请重试。")
		}
	}
	switch cmd {
	case "异火寻缘", "购买焚诀", "合成焚诀":
		if cmd == "异火寻缘" && len(fields) == 1 {
			panel, markup, err := spiritFireSeekingPanel(user, now)
			if err != nil {
				fail(err)
				break
			}
			show(panel, markup)
			break
		}
		quantity := 1
		if cmd == "合成焚诀" {
			if len(fields) != 1 {
				send("用法：合成焚诀（10张残页合成一本）")
				break
			}
		} else {
			usage := " 1 或 " + cmd + " 10"
			if cmd == "异火寻缘" {
				usage = " 次数（1–10）"
			}
			if len(fields) != 2 {
				send("用法：" + cmd + usage)
				break
			}
			n, err := strconv.Atoi(fields[1])
			if err != nil || n < 1 || n > spiritfire.SeekingDailyLimit || (cmd == "购买焚诀" && n != 1 && n != 10) {
				send("用法：" + cmd + usage)
				break
			}
			quantity = n
		}
		action := map[string]string{"异火寻缘": "seek", "购买焚诀": "scroll_buy", "合成焚诀": "scroll_merge"}[cmd]
		q, err := fireSeekQuote(user, action, quantity, now)
		if err != nil {
			fail(err)
		} else {
			show(seekingQuoteText(q), fireQuoteKeyboard(q))
		}
	case "异火榜", "异火持有榜":
		text, err := spiritFireBoard(cmd == "异火持有榜", now)
		if err != nil {
			fail(err)
		} else {
			send(text)
		}
	case "我的异火", "焚诀":
		text, keys, err := renderFireCard(user, "home", 0, now)
		if err != nil {
			fail(err)
		} else {
			show(text, keys)
		}
	case "启用异火":
		if len(fields) < 2 {
			send("用法：启用异火 编号 编号…；只启用一火无需掌控，融合多火须全部已掌控。发送“启用异火 无”关闭。次日生效。")
			break
		}
		ids := []uint{}
		valid := true
		if !(len(fields) == 2 && fields[1] == "无") {
			for _, v := range fields[1:] {
				n, err := strconv.ParseUint(v, 10, 32)
				if err != nil || n == 0 {
					valid = false
					break
				}
				ids = append(ids, uint(n))
			}
		}
		if !valid {
			send("请输入异火榜中的数字编号。")
			break
		}
		if err := spiritfire.Equip(storage.DB, user, ids, now); err != nil {
			fail(err)
		} else {
			send("✅ 异火搭配已保存，北京时间次日生效。")
		}
	case "学习异火", "回收异火", "放弃异火":
		if len(fields) != 2 {
			send("用法：" + cmd + " 异火编号；编号见“我的异火”。")
			break
		}
		id, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil || id == 0 {
			send("请输入正确异火编号。")
			break
		}
		action := map[string]string{"学习异火": "learn", "回收异火": "cashout", "放弃异火": "release"}[cmd]
		fire, err := spiritfire.Owned(storage.DB, user, uint(id))
		if err != nil {
			fail(err)
			break
		}
		q, err := spiritfire.Quote(storage.DB, user, uint(id), action, now)
		if err != nil {
			fail(err)
			break
		}
		show(fireAssetQuoteText(q, fire.Name), fireQuoteKeyboard(q))
	case "确认异火":
		if len(fields) != 2 {
			send("请回复：确认异火 确认单编号")
			break
		}
		if err := spiritfire.Confirm(storage.DB, user, fields[1], now); err != nil {
			fail(err)
		} else {
			receipt, err := seekingReceipt(user, fields[1])
			if err != nil {
				send("✅ 操作已完成，但回执读取失败；请重新确认同一确认单查看，或发送“异火寻缘”核对资产。")
				break
			}
			if receipt != "" {
				send(receipt)
				break
			}
			send("✅ 异火操作已完成。可发送“我的异火”查看；需要启用时请重新选择搭配，修为效果次日生效。")
		}
	case "查看异火配置", "设置异火配置":
		if err := spiritfire.RequireAdmin(storage.DB, user); err != nil {
			send("仅超级管理员可查看和设置异火配置。")
			break
		}
		if cmd == "查看异火配置" {
			r, err := spiritfire.RulesAt(storage.DB, spiritfire.Day(now))
			if err != nil {
				fail(err)
				break
			}
			send("当前异火配置：\n" + spiritfire.Encode(r) + "\n使用：设置异火配置 完整JSON\n概率按百分数，prices和percents依次为黄、玄、地、天；修改后二次确认，次日生效。")
			break
		}
		raw := strings.TrimSpace(strings.TrimPrefix(text, cmd))
		r, err := spiritfire.ParseRules(raw)
		if err != nil {
			fail(err)
			break
		}
		q, err := spiritfire.RulesQuote(storage.DB, user, r, now)
		if err != nil {
			fail(err)
			break
		}
		send("异火配置将于北京时间次日生效：\n" + q.RulesJSON + "\n回复：" + textfmt.Copyable("确认异火 "+q.ID))
	}
	return true
}

func spiritFireBoard(holders bool, now time.Time) (string, error) {
	var fs []model.SpiritFire
	if err := storage.DB.Order("rank").Find(&fs).Error; err != nil {
		return "", err
	}
	r, err := spiritfire.RulesAt(storage.DB, spiritfire.Day(now))
	if err != nil {
		return "", err
	}
	var users []model.User
	if err := storage.DB.Select("telegram_id", "username", "display_name", "nickname").Find(&users).Error; err != nil {
		return "", err
	}
	names := map[int64]string{}
	for _, u := range users {
		names[u.TelegramID] = textfmt.FormatPlainValue(u.GroupDisplayLabel())
	}
	ownerName := func(id int64) string {
		if n := names[id]; n != "" {
			return fmt.Sprintf("%s（%d）", n, id)
		}
		return fmt.Sprint(id)
	}
	var b strings.Builder
	if !holders {
		var owned, unowned []model.SpiritFire
		var special string
		for _, f := range fs {
			switch {
			case f.Rank == 1:
				special = "#1 帝炎｜特殊｜暂未开放"
			case f.OwnerID != 0:
				owned = append(owned, f)
			default:
				unowned = append(unowned, f)
			}
		}
		b.WriteString("🔥 全服异火榜\n每种唯一，编号与原著榜位一致。\n\n")
		for _, section := range []struct {
			title, empty string
			fires        []model.SpiritFire
		}{
			{"已认主", "尚无异火认主。", owned},
			{"未认主", "所有已开放异火均已认主。", unowned},
		} {
			fmt.Fprintf(&b, "%s（%d）\n", section.title, len(section.fires))
			if len(section.fires) == 0 {
				fmt.Fprintln(&b, section.empty)
			}
			for _, f := range section.fires {
				fmt.Fprintf(&b, "#%d %s｜%s阶｜+%d%%｜基价%d", f.ID, f.Name, spiritfire.GradeName(f.Grade), r.Percents[f.Grade], r.Prices[f.Grade])
				if f.OwnerID != 0 {
					fmt.Fprintf(&b, "｜%s", ownerName(f.OwnerID))
				}
				if f.ListingID != 0 {
					fmt.Fprintf(&b, "｜交易中 #%d", f.ListingID)
				}
				b.WriteByte('\n')
			}
			b.WriteByte('\n')
		}
		if special != "" {
			b.WriteString(special)
		}
		return strings.TrimRight(b.String(), "\n"), nil
	}
	type entry struct {
		ID           int64
		Count, Score int
		At           time.Time
	}
	m := map[int64]*entry{}
	for _, f := range fs {
		if f.OwnerID == 0 {
			continue
		}
		e := m[f.OwnerID]
		if e == nil {
			e = &entry{ID: f.OwnerID}
			m[f.OwnerID] = e
		}
		e.Count++
		e.Score += f.Grade + 1
		if f.AcquiredAt.After(e.At) {
			e.At = f.AcquiredAt
		}
	}
	var wallets []model.SpiritFireWallet
	if err := storage.DB.Find(&wallets).Error; err != nil {
		return "", err
	}
	for _, w := range wallets {
		if e := m[w.UserID]; e != nil && !w.HoldingsChangedAt.IsZero() {
			e.At = w.HoldingsChangedAt
		}
	}
	entries := []*entry{}
	for _, e := range m {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		a, c := entries[i], entries[j]
		if a.Count != c.Count {
			return a.Count > c.Count
		}
		if a.Score != c.Score {
			return a.Score > c.Score
		}
		if !a.At.Equal(c.At) {
			return a.At.Before(c.At)
		}
		return a.ID < c.ID
	})
	b.WriteString("🏆 异火持有榜\n\n")
	for i, e := range entries {
		fmt.Fprintf(&b, "%d. %s｜%d种｜品阶分%d\n", i+1, ownerName(e.ID), e.Count, e.Score)
	}
	if len(entries) == 0 {
		b.WriteString("尚无异火认主。")
	}
	return b.String(), nil
}
func spiritFirePanel(user int64, now time.Time) (string, error) {
	var fs []model.SpiritFire
	var masters int64
	var w model.SpiritFireWallet
	var today model.SpiritFireDaily
	var next []uint
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		if err := tx.Order("rank").Find(&fs).Error; err != nil {
			return err
		}
		var err error
		masters, err = spiritfire.MasteryCount(tx, user)
		if err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", user).First(&w).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		today, err = spiritfire.Snapshot(tx, user, spiritfire.Day(now))
		if err != nil {
			return err
		}
		next, err = spiritfire.LoadoutAt(tx, user, spiritfire.Tomorrow(now))
		return err
	})
	if err != nil {
		return "", err
	}
	var todayIDs []uint
	if err := json.Unmarshal([]byte(today.FireIDs), &todayIDs); err != nil {
		return "", err
	}
	var holdings, listed int
	names := map[uint]string{}
	for _, fire := range fs {
		names[fire.ID] = html.EscapeString(fire.Name)
		if fire.OwnerID == user {
			holdings++
			if fire.ListingID != 0 {
				listed++
			}
		}
	}
	formatLoadout := func(ids []uint) string {
		if len(ids) == 0 {
			return "未启用"
		}
		labels := make([]string, 0, len(ids))
		for _, id := range ids {
			labels = append(labels, names[id])
		}
		return strings.Join(labels, "、")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🔥 <b>我的异火与焚诀</b>\n\n<b>今日生效</b> · +%g%%\n%s\n\n<b>明日搭配</b> · %s\n%s\n\n<b>收藏与焚诀</b>\n持有 %d 种 · 在售 %d 种 · 历史掌控 %d 种\n古卷 %d 本 · 残页 %d 张\n下一种掌控：%d 积分 + %d 本古卷\n累计寻缘及购卷消耗：%d 积分\n\n<b>今日修为</b>\n", today.EffectivePercent(), formatLoadout(todayIDs), spiritfire.Tomorrow(now), formatLoadout(next), holdings, listed, masters, w.Scrolls, w.Fragments, masters*1500, masters, w.SeekingSpent)
	stat, ok, err := GetTodayDailyListeningStatChecked(user, now)
	if err != nil {
		return "", err
	}
	if ok && !DailyListeningCultivationSettled(stat) {
		b.WriteString("今日净修为：待结算，可发送「刷新我的今日净修为」重试。\n")
	} else if ok {
		fmt.Fprintf(&b, "今日基础净修为：%.2f小时\n异火额外修为：%.2f小时\n最终净修为：%.2f小时\n", stat.BaseCultivationHours, stat.SpiritFireHours, stat.BaseCultivationHours+stat.SpiritFireHours+stat.SectOwnerBonusHours)
		b.WriteString(html.EscapeString(SectOwnerDailyBonusLine(stat)))
	} else {
		b.WriteString("暂无今日修为记录。")
	}
	return strings.TrimSpace(b.String()), nil
}
