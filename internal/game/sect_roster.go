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
		upgradeText = fmt.Sprintf("下级需要资金 %s · 声望 %s", textfmt.Number(nextFundsCost), textfmt.Number(nextPrestigeNeed))
	}
	cave := "未开放"
	if member.CaveUnlockedAt != nil {
		cave = "已解锁"
	} else if sect.Level >= sectCaveUnlockLevel {
		cave = "可解锁"
	}
	telegram.ReplyHTML(bot, msg.Chat.ID, fmt.Sprintf("🏯 <b>%s</b> · Lv.%d · 👥 %d/%s\n"+
		"声望 %s · 资金 %s\n%s\n\n"+
		"👤 <b>%s</b> · 洞府%s\n个人贡献 %s · 本周 %s\n个人声望 %s",
		html.EscapeString(sect.Name), sect.Level, sect.MemberCount, html.EscapeString(maxMembersText),
		textfmt.Number(sect.Prestige), textfmt.Number(sect.Funds), upgradeText, roleText, cave,
		textfmt.Number(member.Contribution), textfmt.Number(member.WeeklyContribution), textfmt.Number(member.PersonalPrestige)))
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
	header := "🏯 <b>万宗风云榜</b>\n\n"
	footer := fmt.Sprintf("💡 <code>创建宗门 名称</code> · 宗主次日起基础净修为 +%d%%", sectbonus.Percent)
	rows := make([]textfmt.TelegramNameRow, len(sects))
	for i, sect := range sects {
		maxMembersText := sectMaxMembersDisplayText(sect, "sect_rank", msg.From.ID)
		rows[i] = textfmt.TelegramNameRow{
			Prefix: fmt.Sprintf("%s<b>%s</b> · Lv.%d · 👥 %d/%s\n　👑 宗主：", textfmt.RankPrefix(i+1), html.EscapeString(sect.Name), sect.Level, sect.MemberCount, html.EscapeString(maxMembersText)),
			UserID: sect.OwnerID, Name: textfmt.BoardName(names.Or(sect.OwnerID, sect.OwnerName), "宗主"),
			Suffix: fmt.Sprintf("\n　声望 <b>%s</b> · 资金 %s\n\n", textfmt.Number(sect.Prestige), textfmt.Number(sect.Funds)),
		}
	}

	telegram.ReplyHTML(bot, msg.Chat.ID, textfmt.FormatTelegramNamePageHTML(header, footer, rows))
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

	memberBoardPage(sect, members, totalMembers, page).send(bot, msg.Chat.ID)
}

const contributionPagePrefix = "sect_total:"
const weeklyPagePrefix = "sect_week:"

func HandleSectMemberPageCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if cb == nil || cb.From == nil {
		return false
	}
	kind, payload, ok := strings.Cut(cb.Data, ":")
	prefix := kind + ":"
	if !ok || (prefix != sectMemberPageCallbackPrefix && prefix != contributionPagePrefix && prefix != weeklyPagePrefix) {
		return false
	}
	if cb.Message == nil || cb.Message.Chat == nil {
		telegram.AnswerCallback(bot, cb.ID, "榜单已失效，请重新查询")
		return true
	}
	sectIDText, pageText, bound := strings.Cut(payload, ":")
	if !bound {
		pageText = payload
	}
	page, err := strconv.Atoi(pageText)
	if err != nil || page < 1 {
		telegram.AnswerCallback(bot, cb.ID, "页码无效")
		return true
	}
	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, cb.From.ID, &member, false); err != nil {
		if errors.Is(err, storage.ErrNotInSect) {
			telegram.AnswerCallback(bot, cb.ID, "你尚未加入宗门")
		} else {
			telegram.AnswerCallback(bot, cb.ID, "成员档案读取失败")
		}
		return true
	}
	// Old private member-list buttons contained only the page number.
	if (bound && sectIDText != strconv.FormatInt(member.SectID, 10)) || (!bound && (prefix != sectMemberPageCallbackPrefix || !cb.Message.Chat.IsPrivate())) {
		telegram.AnswerCallback(bot, cb.ID, "请重新查询本宗榜单")
		return true
	}
	var view boardPage
	if prefix == sectMemberPageCallbackPrefix {
		var sect model.Sect
		var members []model.SectMember
		var total int
		sect, members, total, page, err = loadSectMemberListPage(member.SectID, page)
		if err == nil {
			view = memberBoardPage(sect, members, total, page)
		}
	} else {
		view, err = loadContributionPage(member.SectID, prefix == weeklyPagePrefix, page)
	}
	if err != nil {
		log.Printf("宗门榜单读取失败: %s", textfmt.FormatPlainError(err))
		telegram.AnswerCallback(bot, cb.ID, "榜单读取失败")
		return true
	}
	view.edit(bot, cb)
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
		Order("CASE role WHEN 'owner' THEN 0 WHEN 'elder' THEN 1 ELSE 2 END, contribution DESC, joined_at ASC, user_id ASC").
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

func memberBoardPage(sect model.Sect, members []model.SectMember, total, page int) boardPage {
	capText := sectMaxMembersDisplayText(sect, "sect_member_list", 0)
	return boardPage{
		text: formatSectMemberListPageWithMax(sect, members, total, page, capText),
		page: page, markup: telegram.NumberedPages(fmt.Sprintf("%s%d:", sectMemberPageCallbackPrefix, sect.ID), page, sectMemberListTotalPages(total)),
	}
}

func sectRoleLabel(role string) string {
	switch role {
	case SectRoleOwner:
		return " 👑宗主"
	case SectRoleElder:
		return " 🔹长老"
	default:
		return ""
	}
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

	header := fmt.Sprintf("🏯 <b>%s 宗门成员</b>%s\n👥 %d/%s 人\n\n", html.EscapeString(sect.Name), boardPageLabel(page, totalPages), totalMembers, html.EscapeString(maxMembersText))
	if len(members) == 0 {
		return header + "暂无成员。"
	}
	rows := make([]textfmt.TelegramNameRow, len(members))
	for index, member := range members {
		realmName := realmNames[member.UserID]
		if strings.TrimSpace(realmName) == "" {
			realmName = "【未修炼】"
		}
		role := sectRoleLabel(member.Role)
		rows[index] = textfmt.TelegramNameRow{
			Prefix: fmt.Sprintf("%d. ", startRank+index), UserID: member.UserID,
			Name:   textfmt.BoardName(names.Or(member.UserID, member.UserName), role),
			Suffix: fmt.Sprintf("%s\n　└ %s · 贡献 <b>%s</b>\n", role, html.EscapeString(realmName), textfmt.Number(member.Contribution)),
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
