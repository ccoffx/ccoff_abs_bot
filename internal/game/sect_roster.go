package game

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/rankings"
	"ccoff-abs-bot/internal/sectbonus"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleMySect(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, msg.From.ID, &member, false); err != nil {
		replySectMemberReadError(bot, msg.Chat.ID, msg.From.ID, err, "你尚未加入宗门。\n"+SectOwnerCultivationPerkText+"\n可发送 `创建宗门 名称` 创建宗门，或发送 `加入宗门 名称` 加入已有宗门。", "我的宗门")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, msg.Chat.ID, "宗门档案读取失败，请稍后再试。")
		return
	}

	roleText := getSectRoleText(member.Role)
	maxMembersText := sectMaxMembersDisplayText(sect, "my_sect", msg.From.ID)
	nextFundsCost, nextPrestigeNeed := getSectUpgradeRequirement(sect.Level)
	upgradeText := "已达最高等级"
	if sect.Level < sectMaxLevel {
		upgradeText = fmt.Sprintf("下级需要资金 `%d`，声望 `%d`", nextFundsCost, nextPrestigeNeed)
	}
	telegram.ReplyText(bot, msg.Chat.ID, fmt.Sprintf(
		"**我的宗门**\n\n%s\n\n"+
			"宗门：**%s**\n"+
			"职位：`%s`\n"+
			"等级：`%d`\n"+
			"声望：`%d`\n"+
			"资金：`%d`\n"+
			"成员：`%d/%s`\n\n"+
			"升级：%s\n\n"+
			"个人贡献：`%d`\n"+
			"本周贡献：`%d`\n"+
			"个人声望：`%d`\n"+
			"洞府：`%s`",
		SectOwnerCultivationPerkText,
		textfmt.EscapeMarkdown(sect.Name),
		roleText,
		sect.Level,
		sect.Prestige,
		sect.Funds,
		sect.MemberCount,
		maxMembersText,
		upgradeText,
		member.Contribution,
		member.WeeklyContribution,
		member.PersonalPrestige,
		func() string {
			if member.CaveUnlockedAt != nil {
				return "已解锁"
			}
			if sect.Level >= sectCaveUnlockLevel {
				return "可解锁"
			}
			return "未开放"
		}(),
	))
}

func handleSectRank(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	var sects []model.Sect
	if err := rankings.Sects(storage.DB).
		Limit(10).
		Find(&sects).Error; err != nil {
		telegram.ReplyText(bot, msg.Chat.ID, "宗门排行榜读取失败，请稍后再试。")
		return
	}

	if len(sects) == 0 {
		telegram.ReplyText(bot, msg.Chat.ID, "暂无宗门上榜。\n\n"+SectOwnerCultivationPerkText+"\n发送 `创建宗门 名称`，开创第一个宗门。")
		return
	}

	names := storage.LoadGroupNames(storage.DB, sects, func(sect model.Sect) int64 { return sect.OwnerID })
	header := fmt.Sprintf("<b>宗门排行榜 Top 10</b>\n\n👑 <b>宗主专享 · 每日基础净修为 +%d%%</b>（身份变更次日生效）\n发送 <code>创建宗门 名称</code> 自立门户。\n\n", sectbonus.Percent)
	rows := make([]textfmt.TelegramNameRow, len(sects))
	for i, sect := range sects {
		maxMembersText := sectMaxMembersDisplayText(sect, "sect_rank", msg.From.ID)
		rows[i] = textfmt.TelegramNameRow{
			Prefix: fmt.Sprintf("%d <b>%s</b>\n等级 <code>%d</code> 声望 <code>%d</code> 资金 <code>%d</code> 成员 <code>%d/%s</code>\n宗主：",
				i+1, html.EscapeString(sect.Name), sect.Level, sect.Prestige, sect.Funds, sect.MemberCount, html.EscapeString(maxMembersText)),
			UserID: sect.OwnerID,
			Name:   names.Or(sect.OwnerID, sect.OwnerName),
			Suffix: "\n\n",
		}
	}

	telegram.ReplyHTML(bot, msg.Chat.ID, textfmt.FormatTelegramNamePageHTML(header, "", rows))
}

func handleSectMembers(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	page := 1
	var myMember model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, msg.From.ID, &myMember, false); err != nil {
		replySectMemberReadError(bot, msg.Chat.ID, msg.From.ID, err, "你尚未加入宗门。", "宗门成员")
		return
	}

	sect, members, totalMembers, page, err := loadSectMemberListPage(myMember.SectID, page)
	if err != nil {
		telegram.ReplyText(bot, msg.Chat.ID, "宗门成员列表读取失败，请稍后再试。")
		return
	}

	sendSectMemberListPage(bot, msg.Chat.ID, sect, members, totalMembers, page)
}

func HandleSectMemberPageCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if cb == nil || cb.From == nil || cb.Message == nil || cb.Message.Chat == nil {
		return false
	}
	if !strings.HasPrefix(cb.Data, sectMemberPageCallbackPrefix) {
		return false
	}

	pageText := strings.TrimPrefix(cb.Data, sectMemberPageCallbackPrefix)
	page, err := strconv.Atoi(pageText)
	if err != nil || page < 1 {
		telegram.AnswerCallback(bot, cb.ID, "页码无效")
		return true
	}

	var myMember model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, cb.From.ID, &myMember, false); err != nil {
		if errors.Is(err, storage.ErrNotInSect) {
			telegram.AnswerCallback(bot, cb.ID, "你尚未加入宗门")
		} else {
			log.Printf("⚠️ 宗门成员分页读取成员失败: user=%d err=%s", cb.From.ID, textfmt.FormatPlainError(err))
			telegram.AnswerCallback(bot, cb.ID, "成员档案读取失败")
		}
		return true
	}

	sect, members, totalMembers, actualPage, err := loadSectMemberListPage(myMember.SectID, page)
	if err != nil {
		telegram.AnswerCallback(bot, cb.ID, "成员列表读取失败")
		return true
	}

	markup := sectMemberListPageMarkup(actualPage, sectMemberListTotalPages(totalMembers))
	edit := tgbotapi.NewEditMessageText(cb.Message.Chat.ID, cb.Message.MessageID, formatSectMemberListPage(sect, members, totalMembers, actualPage))
	edit.ParseMode = tgbotapi.ModeHTML
	edit.ReplyMarkup = &markup
	if _, err := bot.Send(telegram.PrepareCopyable(edit)); err != nil {
		log.Printf("⚠️ 宗门成员列表分页消息编辑失败: chat=%d message=%d user=%d page=%d err=%s", cb.Message.Chat.ID, cb.Message.MessageID, cb.From.ID, actualPage, textfmt.FormatTelegramSendError(err))
		telegram.AnswerCallback(bot, cb.ID, "分页刷新失败")
		return true
	}

	telegram.AnswerCallback(bot, cb.ID, fmt.Sprintf("第 %d 页", actualPage))
	return true
}

func loadSectMemberListPage(sectID int64, page int) (model.Sect, []model.SectMember, int, int, error) {
	var sect model.Sect
	if err := storage.DB.Where("id = ?", sectID).First(&sect).Error; err != nil {
		return sect, nil, 0, 1, err
	}

	if page < 1 {
		page = 1
	}
	var totalMembers int64
	if err := storage.DB.Model(&model.SectMember{}).Where("sect_id = ?", sectID).Count(&totalMembers).Error; err != nil {
		return sect, nil, 0, page, err
	}
	totalPages := sectMemberListTotalPages(int(totalMembers))
	if page > totalPages {
		page = totalPages
	}

	var members []model.SectMember
	if err := storage.DB.Where("sect_id = ?", sectID).
		Order("role DESC, contribution DESC, joined_at ASC").
		Limit(sectMemberListPageSize).
		Offset((page - 1) * sectMemberListPageSize).
		Find(&members).Error; err != nil {
		return sect, nil, int(totalMembers), page, err
	}
	return sect, members, int(totalMembers), page, nil
}

func sectMemberListTotalPages(totalMembers int) int {
	if totalMembers <= 0 {
		return 1
	}
	pages := (totalMembers + sectMemberListPageSize - 1) / sectMemberListPageSize
	if pages < 1 {
		return 1
	}
	return pages
}

func sendSectMemberListPage(bot *tgbotapi.BotAPI, chatID int64, sect model.Sect, members []model.SectMember, totalMembers int, page int) {
	maxMembersText := sectMaxMembersDisplayText(sect, "sect_member_list", 0)
	msg := telegram.NewHTMLMessage(chatID, formatSectMemberListPageWithMax(sect, members, totalMembers, page, maxMembersText))
	msg.ReplyMarkup = sectMemberListPageMarkup(page, sectMemberListTotalPages(totalMembers))
	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("⚠️ 宗门成员列表发送失败: chat=%d sect=%d page=%d err=%s", chatID, sect.ID, page, textfmt.FormatTelegramSendError(err))
	}
}

func formatSectMemberListPage(sect model.Sect, members []model.SectMember, totalMembers int, page int) string {
	return formatSectMemberListPageWithMax(sect, members, totalMembers, page, strconv.Itoa(getSectMaxMembersWithTech(sect)))
}

func formatSectMemberListPageWithMax(sect model.Sect, members []model.SectMember, totalMembers int, page int, maxMembersText string) string {
	totalPages := sectMemberListTotalPages(totalMembers)
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	startRank := (page-1)*sectMemberListPageSize + 1

	realmNames := loadSectMemberRealmNames(members)
	names := storage.LoadGroupNames(storage.DB, members, func(member model.SectMember) int64 { return member.UserID })

	header := fmt.Sprintf("<b>%s 宗门成员</b>\n成员：<code>%d/%s</code>\n页码：<code>%d/%d</code>\n\n", html.EscapeString(sect.Name), totalMembers, html.EscapeString(maxMembersText), page, totalPages)
	if len(members) == 0 {
		return header + "暂无成员。"
	}
	rows := make([]textfmt.TelegramNameRow, len(members))
	for index, member := range members {
		realmName := realmNames[member.UserID]
		if strings.TrimSpace(realmName) == "" {
			realmName = "【尚未踏入修炼之途】"
		}
		rows[index] = textfmt.TelegramNameRow{
			Prefix: fmt.Sprintf("%d. ", startRank+index),
			UserID: member.UserID,
			Name:   names.Or(member.UserID, member.UserName),
			Suffix: fmt.Sprintf(" [%s] %s 贡献 <code>%d</code>\n", getSectRoleText(member.Role), html.EscapeString(realmName), member.Contribution),
		}
	}
	return strings.TrimRight(textfmt.FormatTelegramNamePageHTML(header, "", rows), "\n")
}

// loadSectMemberRealmNames 一次性批量读取本页成员的修为境界，避免逐人查询造成 N+1。
// 返回 user_id -> 境界名（如【五星大斗师】）；查不到修为档案的成员不在 map 中。
func loadSectMemberRealmNames(members []model.SectMember) map[int64]string {
	realmNames := make(map[int64]string, len(members))
	if len(members) == 0 || storage.DB == nil {
		return realmNames
	}

	userIDs := make([]int64, 0, len(members))
	for _, m := range members {
		if m.UserID != 0 {
			userIDs = append(userIDs, m.UserID)
		}
	}
	if len(userIDs) == 0 {
		return realmNames
	}

	var cultivations []model.Cultivation
	if err := storage.DB.Where("user_id IN ?", userIDs).Find(&cultivations).Error; err != nil {
		log.Printf("⚠️ 宗门成员列表批量读取修为失败: count=%d err=%s", len(userIDs), textfmt.FormatPlainError(err))
		return realmNames
	}
	for i := range cultivations {
		cul := cultivations[i]
		realmNames[cul.UserID] = GetRealmName(&cul)
	}
	return realmNames
}

func sectMemberListPageMarkup(page int, totalPages int) tgbotapi.InlineKeyboardMarkup {
	if totalPages <= 1 {
		// Telegram requires an array even when there are no pagination buttons.
		return tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{}}
	}
	row := make([]tgbotapi.InlineKeyboardButton, 0, 2)
	if page > 1 {
		row = append(row, tgbotapi.NewInlineKeyboardButtonData("\u4e0a\u4e00\u9875", fmt.Sprintf("%s%d", sectMemberPageCallbackPrefix, page-1)))
	}
	if page < totalPages {
		row = append(row, tgbotapi.NewInlineKeyboardButtonData("\u4e0b\u4e00\u9875", fmt.Sprintf("%s%d", sectMemberPageCallbackPrefix, page+1)))
	}
	return tgbotapi.NewInlineKeyboardMarkup(row)
}
