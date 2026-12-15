package app

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) menuReader() bool {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text

	if strings.Contains(text, "药园") {
		game.HandleGardenEntry(bot, msg)
		return true
	}

	if text == "📚 待处理求书" || text == "待处理求书" {
		if !books.IsBookRequestAdmin(userID) {
			telegram.SendPlainText(bot, chatID, "❌ 权限不足。")
			return true
		}

		books.ShowPendingBookRequests(bot, chatID)
		return true
	}

	if text == "📚 我的处理工单" || text == "我的处理工单" {
		if !books.IsBookRequestAdmin(userID) {
			telegram.SendPlainText(bot, chatID, "❌ 权限不足。")
			return true
		}

		books.ShowMyClaimedBookRequests(bot, chatID, userID)
		return true
	}

	if text == "📋 我的求书" || text == "我的求书" {
		books.ShowMyBookRequests(bot, chatID, userID)
		return true
	}

	if text == "📚 求书" || text == "求书" {
		books.HandleBookRequestStart(bot, msg, session)
		return true
	}

	if text == "我的流水" || text == "积分流水" || text == "📒 我的流水" || strings.HasPrefix(text, "查流水") {
		handlePointTransactionQuery(bot, chatID, userID, text)
		return true
	}

	if text == "审计概览" || strings.HasPrefix(text, "查审计概览") {
		handleAuditSummaryQuery(bot, chatID, userID, text)
		return true
	}

	if text == "审计日志" || strings.HasPrefix(text, "查审计") {
		handleAuditLogQuery(bot, chatID, userID, text)
		return true
	}

	if strings.Contains(text, "获取线路") || (strings.Contains(text, "获取") && strings.Contains(text, "线路")) {
		var cfg model.SystemConfig
		lines := "⚠️ 管理员暂未配置任何线路，请稍后再试。"
		if err := storage.DB.Where("key = ?", "server_lines").First(&cfg).Error; err == nil && cfg.Value != "" {
			lines = storage.ServerLinesMarkdownBody(cfg.Value)
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("⚠️ 用户获取线路读取配置失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			lines = "⚠️ 线路配置暂时读取失败，请稍后再试。"
		}
		telegram.ReplyText(bot, chatID, "🗺️ **服务器实时线路**\n\n"+lines)
		return true
	}

	if strings.Contains(text, "我的信息") {
		var u model.User
		userErr := storage.DB.Where("telegram_id = ?", userID).First(&u).Error
		if userErr == nil {
			statusText := account.ResolveUserAccountStatusDisplay(u, time.Now(), account.AccountStatusDisplaySelf, false).Text
			listeningFreshness := game.CachedListeningFreshness(userID)

			cul := game.GetOrCreateCultivation(userID)
			if cul == nil {
				telegram.ReplyText(bot, chatID, "⚠️ 斗气档案暂时读取失败，请稍后重试。")
				return true
			}
			realmStr := game.GetRealmName(cul)
			todayEffectiveHours := 0.0
			todayEffectiveHoursText := "`待同步`"
			ownerBonusText := game.SectOwnerCultivationPerkText
			if todayStat, ok, err := game.GetTodayDailyListeningStatChecked(userID, time.Now()); err != nil {
				log.Printf("⚠️ 我的信息今日净修为读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
				todayEffectiveHoursText = "`读取失败`"
			} else if ok && !game.DailyListeningCultivationSettled(todayStat) {
				todayEffectiveHoursText = "`待结算`"
			} else if ok {
				todayEffectiveHours = todayStat.BaseCultivationHours + todayStat.SpiritFireHours + todayStat.SectOwnerBonusHours
				todayEffectiveHoursText = fmt.Sprintf("`%.2f`", todayEffectiveHours)
				ownerBonusText += game.SectOwnerDailyBonusLine(todayStat)
			}

			// 🩸 核心新增：天道时间时区计算与周/月度丹毒沉淀勘测
			loc := time.FixedZone("CST", 8*3600)
			now := time.Now().In(loc)

			// 精确计算本周一 00:00:00 的时间节点
			offset := int(now.Weekday()) - 1
			if offset == -1 {
				offset = 6 // 适配周日逻辑
			}
			thisMonday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -offset)

			// 精确计算本月 1 号 00:00:00 的时间节点
			thisMonthFirst := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)

			// 高并发查表：读取该道友周期内的嗑药计数
			countHuiQi, errHuiQi := game.CountManualPillUsage(userID, "回气丹", thisMonday)
			countQingLingYangQi, errQingLingYangQi := game.CountManualPillUsage(userID, "青灵养气丹", thisMonday)
			countWanZaiLingSui, errWanZaiLingSui := game.CountManualPillUsage(userID, "万载灵髓", thisMonthFirst)
			if errHuiQi != nil {
				log.Printf("⚠️ 查询回气丹丹毒计数失败: user=%d err=%s", userID, textfmt.FormatPlainError(errHuiQi))
			}
			if errQingLingYangQi != nil {
				log.Printf("⚠️ 查询青灵养气丹丹毒计数失败: user=%d err=%s", userID, textfmt.FormatPlainError(errQingLingYangQi))
			}
			if errWanZaiLingSui != nil {
				log.Printf("⚠️ 查询万载灵髓丹毒计数失败: user=%d err=%s", userID, textfmt.FormatPlainError(errWanZaiLingSui))
			}

			storage.RefreshUserDisplayName(&u, msg.From)
			// 渲染全新的多维档案面板
			info := fmt.Sprintf("👤 **我的账户档案**\n\n"+
				"🏷️ **群内昵称**: %s\n"+
				"🆔 **TG 绑定ID**: `%d`\n"+
				"🌍 **当前积分**: `%d`\n"+
				"⏳ **账号状态（本地）**: %s\n"+
				"──────────────\n"+
				"📿 **斗气境界**: %s\n"+
				"⏱ **总计修为**: `%.1f` 小时\n"+
				" ├ 🎧 **闭关苦修**: `%.1f` 小时\n"+
				" └ 💊 **丹药药力**: `%.1f` 小时\n"+
				"🌅 **今日净修为**: %s 小时\n"+
				"%s\n"+
				"🪵 **渡劫气运**: `%d` 次失败累积\n"+
				"──────────────\n"+
				"🩸 **【体内丹毒沉淀】** *(每周一零点重置)*\n"+
				"🍵 回气丹: `%s` 次\n"+
				"💊 青灵养气丹: `%s` 次\n"+
				"🍎 万载灵髓: `%s` 次 *(每月限额)*",
				textfmt.TelegramNameMention(userID, u.GroupDisplayLabel(), textfmt.TelegramNameMaxUTF16), userID, u.Points, statusText,
				realmStr, cul.TotalAudioTime+cul.PillAudioTime, cul.TotalAudioTime, cul.PillAudioTime, todayEffectiveHoursText, ownerBonusText, cul.TribulationFails,
				game.ManualPillUsageCountText(countHuiQi, 3, errHuiQi == nil),
				game.ManualPillUsageCountText(countQingLingYangQi, 2, errQingLingYangQi == nil),
				game.ManualPillUsageCountText(countWanZaiLingSui, 1, errWanZaiLingSui == nil))

			if listeningFreshness.Notice != "" {
				info += "\n\n" + listeningFreshness.Notice
			}
			if u.AbsUserID != "" {
				info += "\n🎧 **ABS 登录名**: " + textfmt.Copyable(u.Username)
			}
			telegram.ReplyText(bot, chatID, info)
		} else if errors.Is(userErr, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "⚠️ 您还没有任何资产记录。")
		} else {
			log.Printf("⚠️ 我的信息读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(userErr))
			telegram.ReplyText(bot, chatID, "⚠️ 账户档案暂时读取失败，请稍后重试。")
		}
		return true
	}

	return false
}
