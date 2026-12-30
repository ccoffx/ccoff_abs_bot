package game

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func createSectInTx(tx *gorm.DB, sect *model.Sect) error {
	if tx == nil || sect == nil {
		return fmt.Errorf("SECT_INVALID")
	}
	entry := *sect
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrSectNameExists
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_CREATE_MISSED")
	}
	*sect = entry
	return nil
}

func createSectMemberInTx(tx *gorm.DB, member *model.SectMember) error {
	if tx == nil || member == nil {
		return fmt.Errorf("SECT_MEMBER_INVALID")
	}
	entry := *member
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrAlreadyInSect
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_MEMBER_CREATE_MISSED")
	}
	*member = entry
	return nil
}

func readSectFundsInTx(tx *gorm.DB, sectID int64) (int, error) {
	if tx == nil || sectID <= 0 {
		return 0, fmt.Errorf("INVALID_SECT_FUNDS_READ")
	}

	var sect model.Sect
	if err := tx.Select("funds").Where("id = ?", sectID).First(&sect).Error; err != nil {
		return 0, err
	}
	return sect.Funds, nil
}

func readSectPrestigeInTx(tx *gorm.DB, sectID int64) (int, error) {
	if tx == nil || sectID <= 0 {
		return 0, fmt.Errorf("INVALID_SECT_PRESTIGE_READ")
	}

	var sect model.Sect
	if err := tx.Select("prestige").Where("id = ?", sectID).First(&sect).Error; err != nil {
		return 0, err
	}
	return sect.Prestige, nil
}

func readSectMemberContributionInTx(tx *gorm.DB, memberID uint) (int, error) {
	if tx == nil || memberID == 0 {
		return 0, fmt.Errorf("INVALID_SECT_MEMBER_CONTRIBUTION_READ")
	}

	var member model.SectMember
	if err := tx.Select("contribution").Where("id = ?", memberID).First(&member).Error; err != nil {
		return 0, err
	}
	return member.Contribution, nil
}

func loadSectMemberByUserInTx(tx *gorm.DB, userID int64, member *model.SectMember, forUpdate bool) error {
	if tx == nil || member == nil || userID <= 0 {
		return fmt.Errorf("INVALID_SECT_MEMBER_READ")
	}
	query := tx
	if forUpdate {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := query.Where("user_id = ?", userID).First(member).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return storage.ErrNotInSect
		}
		return err
	}
	return nil
}

func loadTargetSectMemberByUserInTx(tx *gorm.DB, userID int64, sectID int64, member *model.SectMember) error {
	if tx == nil || member == nil || userID <= 0 || sectID <= 0 {
		return fmt.Errorf("INVALID_TARGET_SECT_MEMBER_READ")
	}
	if err := tx.Where("user_id = ? AND sect_id = ?", userID, sectID).First(member).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return storage.ErrTargetNotInSect
		}
		return err
	}
	return nil
}

func replySectMemberReadError(bot *tgbotapi.BotAPI, chatID int64, userID int64, err error, notInSectText string, logLabel string) {
	if errors.Is(err, storage.ErrNotInSect) {
		telegram.ReplyText(bot, chatID, notInSectText)
		return
	}
	log.Printf("⚠️ %s读取宗门成员失败: user=%d err=%s", textfmt.FormatPlainValue(logLabel), userID, textfmt.FormatPlainError(err))
	telegram.ReplyText(bot, chatID, "宗门成员档案读取失败，请稍后再试。")
}

func createSectDailyTaskClaimInTx(tx *gorm.DB, claim *model.SectDailyTaskClaim) error {
	if tx == nil || claim == nil {
		return fmt.Errorf("SECT_DAILY_TASK_CLAIM_INVALID")
	}
	res := tx.Create(claim)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_DAILY_TASK_CLAIM_CREATE_MISSED")
	}
	return nil
}

func createSectWeeklyTaskSettlementInTx(tx *gorm.DB, settlement *model.SectWeeklyTaskSettlement) error {
	if tx == nil || settlement == nil {
		return fmt.Errorf("SECT_WEEKLY_TASK_SETTLEMENT_INVALID")
	}
	settlement.WeekKey = textfmt.FormatPlainValue(settlement.WeekKey)
	settlement.SettledByName = textfmt.FormatPlainValue(settlement.SettledByName)
	res := tx.Create(settlement)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrSectWeeklyTaskAlreadySettled
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_WEEKLY_TASK_SETTLEMENT_CREATE_MISSED")
	}
	return nil
}

func createSectShopPurchaseInTx(tx *gorm.DB, purchase *model.SectShopPurchase) error {
	if tx == nil || purchase == nil {
		return fmt.Errorf("SECT_SHOP_PURCHASE_INVALID")
	}
	purchase.ExchangeType = textfmt.FormatPlainValue(purchase.ExchangeType)
	purchase.DayKey = textfmt.FormatPlainValue(purchase.DayKey)
	res := tx.Create(purchase)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_SHOP_PURCHASE_CREATE_MISSED")
	}
	return nil
}

func createSectCaveRetreatInTx(tx *gorm.DB, retreat *model.SectCaveRetreat) error {
	if tx == nil || retreat == nil {
		return fmt.Errorf("SECT_CAVE_RETREAT_INVALID")
	}
	retreat.Mode = textfmt.FormatPlainValue(retreat.Mode)
	retreat.Status = textfmt.FormatPlainValue(retreat.Status)
	retreat.StartedByName = textfmt.FormatPlainValue(retreat.StartedByName)
	res := tx.Create(retreat)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_CAVE_RETREAT_CREATE_MISSED")
	}
	return nil
}

func canViewSectListeningStats(member model.SectMember) bool {
	return member.Role == SectRoleOwner || member.Role == SectRoleElder
}

type sectContributionRankRow struct {
	UserID             int64
	UserName           string
	Role               string
	JoinedAt           time.Time
	Contribution       int
	WeeklyContribution int
	TotalContribution  int
}

const (
	sectCreateCost               = 100
	sectJoinCost                 = 10
	sectRenameCost               = 50
	sectInitialMaxUsers          = 24
	sectMaxLevel                 = 10
	sectMemberListPageSize       = boardPageSize
	sectMemberPageCallbackPrefix = "sect_members_page:"

	SectRoleOwner  = "owner"
	SectRoleElder  = "elder"
	sectRoleMember = "member"

	sectContributionToPrestigeCost = 3 // 3 贡献 = 1 宗门声望 + 1 个人声望
	sectShopMaxExchangeAmount      = 10000
	sectShopRenewExchangeType      = "renew_7d"
	sectShopRenewDays              = 7
	sectShopRenewContributionCost  = 105
	sectShopRenewPersonalMonthMax  = 1
	sectShopRenewMinJoinedDays     = 7
	sectShopRenewMinTotalContrib   = 300
	sectShopRenewMaxExpireDays     = 45

	sectCaveUnlockLevel            = 4
	sectCaveUnlockContributionCost = 100
	sectCavePersonalRetreatCost    = 8
	sectCavePersonalRetreatHours   = 2
	sectCaveSectRetreatBaseCost    = 60
	sectCaveSectRetreatLevelCost   = 10
	sectCaveSectRetreatHours       = 4
	sectRetreatStatusActive        = "active"
	sectRetreatModePersonal        = "personal"
	sectRetreatModeSect            = "sect"

	sectNameInvalidText = "宗门名需为 2-12 个字符，且不能包含空格、控制字符或 Markdown 特殊符号。"
)

func sectPointDescriptionName(name string) string {
	return textfmt.LotteryDisplayText(name, 80, "-")
}

func sectContributionLogReason(reason string) string {
	return strings.TrimSpace(textfmt.FormatPlainValue(reason))
}

func createSectContributionLogInTx(tx *gorm.DB, logEntry *model.SectContributionLog) error {
	if tx == nil || logEntry == nil {
		return fmt.Errorf("SECT_CONTRIBUTION_LOG_INVALID")
	}
	entry := *logEntry
	entry.Reason = sectContributionLogReason(entry.Reason)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_CONTRIBUTION_LOG_CREATE_MISSED")
	}
	return nil
}

func HandleSectCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil {
		return false
	}

	text = strings.TrimSpace(text)
	if usage := sectCommandUsage(text); usage != "" {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		telegram.SendPlainText(bot, msg.Chat.ID, "用法："+textfmt.Copyable(usage))
		return true
	}
	var run func()

	switch {
	case strings.HasPrefix(text, "确认创建宗门 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "确认创建宗门 "))
		run = func() { handleConfirmCreateSect(bot, msg, name) }
	case strings.HasPrefix(text, "创建宗门 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "创建宗门 "))
		run = func() { handleCreateSect(bot, msg, name) }
	case strings.HasPrefix(text, "确认加入宗门 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "确认加入宗门 "))
		run = func() { handleConfirmJoinSect(bot, msg, name) }
	case strings.HasPrefix(text, "加入宗门 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "加入宗门 "))
		run = func() { handleJoinSect(bot, msg, name) }
	case strings.HasPrefix(text, "捐献宗门 "):
		amount := strings.TrimSpace(strings.TrimPrefix(text, "捐献宗门 "))
		run = func() { HandleDonateSect(bot, msg, amount) }
	case strings.HasPrefix(text, "贡献换声望 "):
		amount := strings.TrimSpace(strings.TrimPrefix(text, "贡献换声望 "))
		run = func() { handleExchangeSectContributionForPrestige(bot, msg, amount) }
	case text == "宗门七日续期":
		run = func() { handleExchangeSectRenew(bot, msg, false) }
	case text == "确认宗门七日续期":
		run = func() { handleExchangeSectRenew(bot, msg, true) }
	case text == "确认解锁洞府":
		run = func() { handleUnlockSectCave(bot, msg, true) }
	case text == "解锁洞府":
		run = func() { handleUnlockSectCave(bot, msg, false) }
	case text == "确认闭关":
		run = func() { handleStartPersonalSectCaveRetreat(bot, msg, true) }
	case text == "闭关":
		run = func() { handleStartPersonalSectCaveRetreat(bot, msg, false) }
	case text == "确认宗门闭关":
		run = func() { handleStartSectCaveRetreat(bot, msg, true) }
	case text == "宗门闭关":
		run = func() { handleStartSectCaveRetreat(bot, msg, false) }
	case strings.HasPrefix(text, "任命长老 "):
		target := strings.TrimSpace(strings.TrimPrefix(text, "任命长老 "))
		run = func() { handleAppointSectRole(bot, msg, target, SectRoleElder) }
	case strings.HasPrefix(text, "任命成员 "):
		target := strings.TrimSpace(strings.TrimPrefix(text, "任命成员 "))
		run = func() { handleAppointSectRole(bot, msg, target, sectRoleMember) }
	case strings.HasPrefix(text, "踢出宗门 "):
		target := strings.TrimSpace(strings.TrimPrefix(text, "踢出宗门 "))
		run = func() { handleKickSectMember(bot, msg, target) }
	case strings.HasPrefix(text, "转让宗主 "):
		target := strings.TrimSpace(strings.TrimPrefix(text, "转让宗主 "))
		run = func() { handleTransferSectOwner(bot, msg, target) }
	case strings.HasPrefix(text, "确认升级科技 "):
		key := strings.TrimSpace(strings.TrimPrefix(text, "确认升级科技 "))
		run = func() { handleUpgradeSectTechnology(bot, msg, key, true) }
	case strings.HasPrefix(text, "升级科技 "):
		key := strings.TrimSpace(strings.TrimPrefix(text, "升级科技 "))
		run = func() { handleUpgradeSectTechnology(bot, msg, key, false) }
	case text == "宗门喇叭" || strings.HasPrefix(text, "宗门喇叭 "):
		content := strings.TrimSpace(strings.TrimPrefix(text, "宗门喇叭"))
		run = func() { handleSectHornStart(bot, msg, sectHornScopeSect, content) }
	case text == "世界喇叭" || strings.HasPrefix(text, "世界喇叭 "):
		content := strings.TrimSpace(strings.TrimPrefix(text, "世界喇叭"))
		run = func() { handleSectHornStart(bot, msg, sectHornScopeWorld, content) }
	// 注意：「确认宗门喇叭 / 确认世界喇叭」不在此路由，
	// 必须落到 state_machine 的 WAITING_CONFIRM_SECT_HORN 会话分支，
	// 由 handleSectHornSession 读取会话中暂存的正文，否则会被当成空正文。
	case strings.HasPrefix(text, "确认宗门改名 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "确认宗门改名 "))
		run = func() { handleConfirmRenameSect(bot, msg, name) }
	case strings.HasPrefix(text, "确认修改宗门名称 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "确认修改宗门名称 "))
		run = func() { handleConfirmRenameSect(bot, msg, name) }
	case strings.HasPrefix(text, "宗门改名 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "宗门改名 "))
		run = func() { handleRenameSect(bot, msg, name) }
	case strings.HasPrefix(text, "修改宗门名称 "):
		name := strings.TrimSpace(strings.TrimPrefix(text, "修改宗门名称 "))
		run = func() { handleRenameSect(bot, msg, name) }
	case text == "宗门科技":
		run = func() { handleSectTechnology(bot, msg) }
	case text == "升级宗门":
		run = func() { handleUpgradeSect(bot, msg) }
	case text == "退出宗门":
		run = func() { handleExitSect(bot, msg) }
	case text == "我的宗门":
		run = func() { handleMySect(bot, msg) }
	case text == "宗门排行":
		run = func() { handleSectRank(bot, msg) }
	case text == "宗门成员":
		run = func() { handleSectMembers(bot, msg) }
	case text == "宗门贡献榜":
		run = func() { handleSectContributionRank(bot, msg, false) }
	case text == "宗门周榜":
		run = func() { handleSectContributionRank(bot, msg, true) }
	case text == "宗门任务":
		run = func() { handleSectTasks(bot, msg) }
	case text == "我的宗门任务":
		run = func() { handleMySectTasks(bot, msg) }
	case text == "领取宗门任务奖励":
		run = func() { handleClaimSectTaskReward(bot, msg) }
	case text == "结算宗门周目标":
		run = func() { handleSettleSectWeeklyTaskReward(bot, msg) }
	case text == "宗门商店":
		run = func() { handleSectShop(bot, msg) }
	case text == "洞府":
		run = func() { handleSectCave(bot, msg) }

	}

	if run == nil {
		return false
	}

	telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
	run()
	return true
}

func sectCommandUsage(text string) string {
	switch text {
	case "创建宗门", "确认创建宗门", "加入宗门", "确认加入宗门":
		return text + " 名称"
	case "宗门改名", "确认宗门改名", "修改宗门名称", "确认修改宗门名称":
		return text + " 新名称"
	case "捐献宗门", "贡献换声望":
		return text + " 数量"
	case "任命长老", "任命成员", "踢出宗门", "转让宗主":
		return text + " Telegram用户ID"
	case "升级科技", "确认升级科技":
		return text + " 科技名称或编号"
	default:
		return ""
	}
}

func validateSectName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) < 2 || len([]rune(name)) > 12 {
		return "", false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	if textfmt.ContainsDisallowedControl(name, false) {
		return "", false
	}
	if strings.ContainsAny(name, " \r\n\t`*_[]") {
		return "", false
	}
	return name, true
}

func getSectMaxMembers(level int) int {
	if level <= 1 {
		return sectInitialMaxUsers
	}
	// 2 级容纳已有的 27 人宗门，此后每级增加一个名额，满级基础上限为 35。
	// 科技仍按每级两个名额叠加，避免恢复到过大的宗门规模。
	return sectInitialMaxUsers + 3 + min(level-2, sectMaxLevel-2)
}

func getSectUpgradeRequirement(level int) (fundsCost int, prestigeNeed int) {
	if level < 1 {
		level = 1
	}

	fundsCost = level * level * 100
	prestigeNeed = level * 50
	return fundsCost, prestigeNeed
}

func getSectRoleText(role string) string {
	switch role {
	case SectRoleOwner:
		return "宗主"
	case SectRoleElder:
		return "长老"
	default:
		return "成员"
	}
}

func sectMaxMembersDisplayText(sect model.Sect, context string, userID int64) string {
	maxMembers, err := getSectMaxMembersWithTechTxChecked(storage.DB, sect)
	if err != nil {
		log.Printf("sect max members display read failed: context=%s sect=%d user=%d err=%s", textfmt.FormatPlainValue(context), sect.ID, userID, textfmt.FormatPlainError(err))
		return "读取失败"
	}
	return strconv.Itoa(maxMembers)
}

func canManageSectMember(operatorRole string, targetRole string) bool {
	if operatorRole == SectRoleOwner {
		return targetRole != SectRoleOwner
	}

	if operatorRole == SectRoleElder {
		return targetRole == sectRoleMember
	}

	return false
}

func canUpgradeSectAsset(role string) bool {
	return role == SectRoleOwner || role == SectRoleElder
}

func parseSectTargetUserID(raw string) (int64, error) {
	targetID, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || targetID <= 0 {
		return 0, fmt.Errorf("invalid Telegram ID")
	}
	return targetID, nil
}

func getTelegramNameForSect(user *tgbotapi.User) string {
	if user == nil {
		return "unknown"
	}
	if strings.TrimSpace(user.UserName) != "" {
		return user.UserName
	}
	if strings.TrimSpace(user.FirstName) != "" {
		return user.FirstName
	}
	return fmt.Sprintf("%d", user.ID)
}

func SectErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrNotInSect):
		return "NOT_IN_SECT"
	case errors.Is(err, storage.ErrTargetNotInSect):
		return "TARGET_NOT_IN_SECT"
	case errors.Is(err, storage.ErrAlreadyInSect):
		return "ALREADY_IN_SECT"
	case errors.Is(err, storage.ErrSectNameExists):
		return "SECT_NAME_EXISTS"
	case errors.Is(err, storage.ErrSectNotFound):
		return "SECT_NOT_FOUND"
	case errors.Is(err, storage.ErrSectFull):
		return "SECT_FULL"
	case errors.Is(err, storage.ErrSectNoPermission):
		return "NO_PERMISSION"
	case errors.Is(err, storage.ErrSectSameName):
		return "SAME_NAME"
	case errors.Is(err, storage.ErrSectFundsNotEnough):
		return "FUNDS_NOT_ENOUGH"
	case errors.Is(err, storage.ErrSectOnlyOwner):
		return "ONLY_OWNER"
	case errors.Is(err, storage.ErrSectMaxLevel):
		return "MAX_LEVEL"
	case errors.Is(err, storage.ErrSectPrestigeNotEnough):
		return "PRESTIGE_NOT_ENOUGH"
	case errors.Is(err, storage.ErrSectResourceNotEnough):
		return "RESOURCE_NOT_ENOUGH"
	case errors.Is(err, storage.ErrSectCannotAppointOwner):
		return "CANNOT_APPOINT_OWNER"
	case errors.Is(err, storage.ErrSectCaveLocked):
		return "SECT_CAVE_LOCKED"
	case errors.Is(err, storage.ErrSectCaveAlreadyUnlocked):
		return "SECT_CAVE_ALREADY_UNLOCKED"
	case errors.Is(err, storage.ErrSectPersonalPrestigeNotEnough):
		return "PERSONAL_PRESTIGE_NOT_ENOUGH"
	case errors.Is(err, storage.ErrSectContributionNotEnough):
		return "CONTRIBUTION_NOT_ENOUGH"
	case errors.Is(err, storage.ErrSectRetreatActive):
		return "SECT_RETREAT_ACTIVE"
	case errors.Is(err, storage.ErrSectRetreatNoEligibleMembers):
		return "SECT_RETREAT_NO_ELIGIBLE_MEMBERS"
	case errors.Is(err, storage.ErrUserNotFound):
		return "USER_NOT_FOUND"
	case errors.Is(err, storage.ErrTrialCannotUseRenewCode):
		return "TRIAL_CANNOT_USE_RENEW_CODE"
	case errors.Is(err, storage.ErrAbsUserIDEmpty):
		return "ABS_USER_ID_EMPTY"
	case errors.Is(err, storage.ErrSectShopRenewMonthlyLimit):
		return "SECT_SHOP_RENEW_MONTHLY_LIMIT"
	case errors.Is(err, storage.ErrSectShopRenewSectLimit):
		return "SECT_SHOP_RENEW_SECT_LIMIT"
	case errors.Is(err, storage.ErrSectShopRenewJoinedTooRecent):
		return "SECT_SHOP_RENEW_JOINED_TOO_RECENT"
	case errors.Is(err, storage.ErrSectShopRenewHistoryTooLow):
		return "SECT_SHOP_RENEW_HISTORY_TOO_LOW"
	case errors.Is(err, storage.ErrSectShopRenewExpireLimit):
		return "SECT_SHOP_RENEW_EXPIRE_LIMIT"
	case errors.Is(err, storage.ErrSectShopRenewPermanent):
		return "SECT_SHOP_RENEW_PERMANENT"
	case errors.Is(err, storage.ErrSectDailyTaskNotAllCompleted):
		return "SECT_DAILY_TASK_NOT_ALL_COMPLETED"
	case errors.Is(err, storage.ErrSectDailyTaskAlreadyClaimed):
		return "ALREADY_CLAIMED"
	case errors.Is(err, storage.ErrSectWeeklyTaskNotAchieved):
		return "SECT_WEEKLY_TASK_NOT_ACHIEVED"
	case errors.Is(err, storage.ErrSectWeeklyTaskAlreadySettled):
		return "SECT_WEEKLY_TASK_ALREADY_SETTLED"
	case err != nil:
		return storage.FallbackBusinessErrorCode(err)
	default:
		return ""
	}
}
