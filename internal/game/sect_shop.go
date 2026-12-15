package game

import (
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/lifecycle"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func parseSectShopRewardAmount(rawAmount string) (int, error) {
	amount, err := strconv.Atoi(strings.TrimSpace(rawAmount))
	if err != nil || amount <= 0 || amount > sectShopMaxExchangeAmount {
		return 0, fmt.Errorf("兑换数量必须在 1-%d 之间", sectShopMaxExchangeAmount)
	}
	return amount, nil
}

func handleSectShop(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门，无法查看宗门商店。", "宗门商店")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门档案读取失败，请稍后再试。")
		return
	}

	now := time.Now()
	monthKey := sectShopMonthKey(now)
	sectRenewUsed := countSectShopRenewClaims(member.SectID, 0, monthKey)
	personalRenewUsed := countSectShopRenewClaims(member.SectID, userID, monthKey)
	sectRenewLimit := sectShopRenewMonthlyLimit(sect.Level)
	currentExpireText, renewAfterText := sectShopRenewPreviewText(userID, now)

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"**%s 宗门商店**\n\n"+
			"个人贡献：`%d`\n\n"+
			"贡献换声望：`%d` 贡献 = `1` 宗门声望 + `1` 个人声望，单次最多 `%d`。\n\n"+
			"宗门七日续期：消耗 `%d` 贡献，为当前 ABS 账号续期 `%d` 天。\n"+
			"本宗本月名额：`%d/%d`\n"+
			"个人本月次数：`%d/%d`\n"+
			"当前到期：`%s`\n"+
			"预计续期后：`%s`\n"+
			"限制：加入满 `%d` 天，历史贡献不少于 `%d`，续期后不超过当前时间 + `%d` 天。",
		textfmt.EscapeMarkdown(sect.Name),
		member.Contribution,
		sectContributionToPrestigeCost,
		sectShopMaxExchangeAmount,
		sectShopRenewContributionCost,
		sectShopRenewDays,
		sectRenewUsed,
		sectRenewLimit,
		personalRenewUsed,
		sectShopRenewPersonalMonthMax,
		textfmt.EscapeMarkdown(currentExpireText),
		textfmt.EscapeMarkdown(renewAfterText),
		sectShopRenewMinJoinedDays,
		sectShopRenewMinTotalContrib,
		sectShopRenewMaxExpireDays,
	))
}

func sectShopMonthKey(t time.Time) string {
	return storage.SignInMonthKey(t)
}

func sectShopRenewMonthlyLimit(level int) int {
	limits := []int{2, 3, 5, 7, 10, 13, 16, 20, 24, 30}
	if level < 1 {
		level = 1
	}
	if level > len(limits) {
		level = len(limits)
	}
	return limits[level-1]
}

func sectShopRenewBaseTime(expireAt *time.Time, now time.Time) time.Time {
	if expireAt == nil || expireAt.Before(now) {
		return now
	}
	return *expireAt
}

func sectShopRenewNextExpireAt(expireAt *time.Time, now time.Time) time.Time {
	return sectShopRenewBaseTime(expireAt, now).AddDate(0, 0, sectShopRenewDays)
}

func sectShopRenewAllowedByExpireLimit(expireAt *time.Time, now time.Time) bool {
	return !sectShopRenewNextExpireAt(expireAt, now).After(now.AddDate(0, 0, sectShopRenewMaxExpireDays))
}

func sectShopRenewRemainingDays(expireAt *time.Time, now time.Time) int {
	if expireAt == nil || !expireAt.After(now) {
		return 0
	}
	return int(math.Ceil(expireAt.Sub(now).Hours() / 24))
}

func sectShopRenewJoinedLongEnough(joinedAt time.Time, now time.Time) bool {
	return !joinedAt.IsZero() && !joinedAt.AddDate(0, 0, sectShopRenewMinJoinedDays).After(now)
}

func sectShopRenewPreviewText(userID int64, now time.Time) (string, string) {
	var u model.User
	if err := storage.DB.Select("expire_at", "is_whitelist").Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		return "读取失败", "-"
	}
	if u.IsWhitelist || u.ExpireAt == nil {
		return "无需续期", "无需续期"
	}
	return u.ExpireAt.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02"),
		sectShopRenewNextExpireAt(u.ExpireAt, now).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
}

func countSectShopRenewClaims(sectID int64, userID int64, monthKey string) int64 {
	var count int64
	query := storage.DB.Model(&model.SectShopRenewClaim{}).
		Where("sect_id = ? AND month_key = ?", sectID, monthKey)
	if userID != 0 {
		query = query.Where("user_id = ?", userID)
	}
	if err := query.Count(&count).Error; err != nil {
		log.Printf("宗门七日续期名额统计失败: sect=%d user=%d month=%s err=%s", sectID, userID, textfmt.FormatPlainValue(monthKey), textfmt.FormatPlainError(err))
		return 0
	}
	return count
}

func countSectShopRenewClaimsTx(tx *gorm.DB, sectID int64, userID int64, monthKey string) (int64, error) {
	var count int64
	query := tx.Model(&model.SectShopRenewClaim{}).
		Where("sect_id = ? AND month_key = ?", sectID, monthKey)
	if userID != 0 {
		query = query.Where("user_id = ?", userID)
	}
	if err := query.Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

func reserveSectShopRenewClaimTx(tx *gorm.DB, sectID int64, userID int64, monthKey string, limit int) (model.SectShopRenewClaim, error) {
	if limit <= 0 {
		return model.SectShopRenewClaim{}, storage.ErrSectShopRenewSectLimit
	}
	for slot := 1; slot <= limit; slot++ {
		claim := model.SectShopRenewClaim{
			SectID:   sectID,
			UserID:   userID,
			MonthKey: monthKey,
			SlotNo:   slot,
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return model.SectShopRenewClaim{}, res.Error
		}
		if res.RowsAffected > 0 {
			return claim, nil
		}
		var own model.SectShopRenewClaim
		if err := tx.Where("user_id = ? AND month_key = ?", userID, monthKey).First(&own).Error; err == nil {
			return model.SectShopRenewClaim{}, storage.ErrSectShopRenewMonthlyLimit
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return model.SectShopRenewClaim{}, err
		}
	}
	return model.SectShopRenewClaim{}, storage.ErrSectShopRenewSectLimit
}

func sectShopMemberTotalContributionTx(tx *gorm.DB, member model.SectMember) (int, error) {
	var total model.SectShopContributionTotal
	if err := tx.Model(&model.SectShopContributionTotal{}).
		Where("sect_id = ? AND user_id = ?", member.SectID, member.UserID).
		Take(&total).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	return member.Contribution + int(total.Spent), nil
}

// exchangeSectContributionForPrestige 贡献→声望兑换核心事务：
// 消耗 rewardPrestige*sectContributionToPrestigeCost 贡献，宗门声望与个人声望各 +rewardPrestige
// （含 SectContributionLog 流水与 SectShopPurchase 记录）。
// 错误原样返回（NOT_IN_SECT / CONTRIBUTION_NOT_ENOUGH 等），调用方用 sectErrorCode 映射文案。
// 贡献换声望：在同一事务内扣贡献并累加宗门与个人声望。
func exchangeSectContributionForPrestige(userID int64, rewardPrestige int) (sectName string, contributionAfter int, personalPrestigeAfter int, err error) {
	costContribution := rewardPrestige * sectContributionToPrestigeCost

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		var member model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &member, true); err != nil {
			return err
		}

		var sect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", member.SectID).
			First(&sect).Error; err != nil {
			return err
		}
		sectName = sect.Name

		res := tx.Model(&model.SectMember{}).
			Where("id = ? AND contribution >= ?", member.ID, costContribution).
			UpdateColumn("contribution", gorm.Expr("contribution - ?", costContribution))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectContributionNotEnough
		}

		sectPrestigeRes := tx.Model(&model.Sect{}).
			Where("id = ?", member.SectID).
			UpdateColumn("prestige", gorm.Expr("prestige + ?", rewardPrestige))
		if sectPrestigeRes.Error != nil {
			return sectPrestigeRes.Error
		}
		if sectPrestigeRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_SHOP_PRESTIGE_SECT_UPDATE_MISSED")
		}

		memberPrestigeRes := tx.Model(&model.SectMember{}).
			Where("id = ?", member.ID).
			UpdateColumn("personal_prestige", gorm.Expr("personal_prestige + ?", rewardPrestige))
		if memberPrestigeRes.Error != nil {
			return memberPrestigeRes.Error
		}
		if memberPrestigeRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_SHOP_PRESTIGE_MEMBER_UPDATE_MISSED")
		}

		prestigeAfter, rerr := readSectPrestigeInTx(tx, member.SectID)
		if rerr != nil {
			return rerr
		}

		if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       member.SectID,
			UserID:       userID,
			Delta:        rewardPrestige,
			Reason:       fmt.Sprintf("贡献兑换宗门声望，消耗 %d 贡献，声望 +%d", costContribution, rewardPrestige),
			RefType:      "sect_shop_prestige",
			RefID:        fmt.Sprintf("%s:%d", SectDayKey(time.Now()), time.Now().UnixNano()),
			BalanceAfter: prestigeAfter,
		}); err != nil {
			return err
		}

		if err := createSectShopPurchaseInTx(tx, &model.SectShopPurchase{
			SectID:           member.SectID,
			UserID:           userID,
			ExchangeType:     "prestige",
			CostContribution: costContribution,
			RewardAmount:     rewardPrestige,
			DayKey:           SectDayKey(time.Now()),
		}); err != nil {
			return err
		}

		contributionAfter, rerr = readSectMemberContributionInTx(tx, member.ID)
		if rerr != nil {
			return rerr
		}
		if err := tx.Select("personal_prestige").Where("id = ?", member.ID).First(&member).Error; err != nil {
			return err
		}
		personalPrestigeAfter = member.PersonalPrestige
		return nil
	})
	return
}

func handleExchangeSectContributionForPrestige(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, rawAmount string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	rewardPrestige, err := parseSectShopRewardAmount(rawAmount)
	if err != nil {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("兑换数量格式错误。\n示例：`贡献换声望 10`\n%s", textfmt.FormatMarkdownError(err)))
		return
	}

	costContribution := rewardPrestige * sectContributionToPrestigeCost
	sectName, contributionAfter, personalPrestigeAfter, err := exchangeSectContributionForPrestige(userID, rewardPrestige)

	if err != nil {
		switch SectErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "你尚未加入宗门，无法兑换宗门声望。")
		case "CONTRIBUTION_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("个人贡献不足，本次兑换需要 `%d` 贡献。", costContribution))
		default:
			log.Printf("⚠️ 宗门贡献兑换声望失败: user=%d reward=%d err=%s", userID, rewardPrestige, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "贡献兑换宗门声望失败，请稍后再试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"已在宗门 **%s** 兑换声望。\n消耗贡献：`%d`\n宗门声望增加：`%d`\n个人声望增加：`%d`\n剩余贡献：`%d`\n当前个人声望：`%d`",
		textfmt.EscapeMarkdown(sectName),
		costContribution,
		rewardPrestige,
		rewardPrestige,
		contributionAfter,
		personalPrestigeAfter,
	))
}

func handleExchangeSectRenew(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, confirmed bool) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	if msg.Chat != nil && !msg.Chat.IsPrivate() {
		telegram.SendPlainText(bot, chatID, "宗门七日续期涉及账号资产，请私聊 Bot 操作。")
		return
	}

	now := time.Now()
	var member model.SectMember
	if err := loadSectMemberByUserInTx(storage.DB, userID, &member, false); err != nil {
		replySectMemberReadError(bot, chatID, userID, err, "你尚未加入宗门，无法使用宗门七日续期。", "宗门七日续期")
		return
	}
	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		telegram.ReplyText(bot, chatID, "宗门档案读取失败，请稍后再试。")
		return
	}
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		telegram.ReplyText(bot, chatID, "本地档案读取失败，无法续期，请稍后再试。")
		return
	}

	monthKey := sectShopMonthKey(now)
	sectUsed := countSectShopRenewClaims(member.SectID, 0, monthKey)
	personalUsed := countSectShopRenewClaims(member.SectID, userID, monthKey)
	sectLimit := sectShopRenewMonthlyLimit(sect.Level)

	if !confirmed {
		currentExpireText, renewAfterText := sectShopRenewPreviewText(userID, now)
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"**宗门七日续期确认**\n\n"+
				"消耗贡献：`%d`\n"+
				"续期天数：`%d`\n"+
				"当前到期：`%s`\n"+
				"预计续期后：`%s`\n"+
				"本宗本月名额：`%d/%d`\n"+
				"个人本月次数：`%d/%d`\n"+
				"限制：加入满 `%d` 天，历史贡献不少于 `%d`，续期后不超过当前时间 + `%d` 天。\n\n"+
				"确认无误请发送：`确认宗门七日续期`",
			sectShopRenewContributionCost,
			sectShopRenewDays,
			textfmt.EscapeMarkdown(currentExpireText),
			textfmt.EscapeMarkdown(renewAfterText),
			sectUsed,
			sectLimit,
			personalUsed,
			sectShopRenewPersonalMonthMax,
			sectShopRenewMinJoinedDays,
			sectShopRenewMinTotalContrib,
			sectShopRenewMaxExpireDays,
		))
		return
	}

	var sectName string
	var contributionAfter int
	var newExpireAt time.Time
	var needReactivate bool
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var lockedMember model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &lockedMember, true); err != nil {
			return err
		}

		var lockedSect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", lockedMember.SectID).
			First(&lockedSect).Error; err != nil {
			return err
		}
		sectName = lockedSect.Name

		var lockedUser model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("telegram_id = ?", userID).
			First(&lockedUser).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrUserNotFound
			}
			return err
		}
		if lockedUser.Status != "active" {
			return storage.ErrAbsUserIDEmpty
		}
		if storage.IsTrialAccount(lockedUser) {
			return storage.ErrTrialCannotUseRenewCode
		}
		if lockedUser.IsWhitelist || lockedUser.ExpireAt == nil {
			return storage.ErrSectShopRenewPermanent
		}
		if strings.TrimSpace(lockedUser.AbsUserID) == "" {
			return storage.ErrAbsUserIDEmpty
		}
		if !sectShopRenewJoinedLongEnough(lockedMember.JoinedAt, now) {
			return storage.ErrSectShopRenewJoinedTooRecent
		}
		monthKey := sectShopMonthKey(now)
		sectUsed, err := countSectShopRenewClaimsTx(tx, lockedMember.SectID, 0, monthKey)
		if err != nil {
			return err
		}
		sectLimit := sectShopRenewMonthlyLimit(lockedSect.Level)
		if sectUsed >= int64(sectLimit) {
			return storage.ErrSectShopRenewSectLimit
		}
		personalUsed, err := countSectShopRenewClaimsTx(tx, lockedMember.SectID, userID, monthKey)
		if err != nil {
			return err
		}
		if personalUsed >= sectShopRenewPersonalMonthMax {
			return storage.ErrSectShopRenewMonthlyLimit
		}
		claim, err := reserveSectShopRenewClaimTx(tx, lockedMember.SectID, userID, monthKey, sectLimit)
		if err != nil {
			return err
		}
		totalContribution, err := sectShopMemberTotalContributionTx(tx, lockedMember)
		if err != nil {
			return err
		}
		if totalContribution < sectShopRenewMinTotalContrib {
			return storage.ErrSectShopRenewHistoryTooLow
		}
		if !sectShopRenewAllowedByExpireLimit(lockedUser.ExpireAt, now) {
			return storage.ErrSectShopRenewExpireLimit
		}

		res := tx.Model(&model.SectMember{}).
			Where("id = ? AND contribution >= ?", lockedMember.ID, sectShopRenewContributionCost).
			UpdateColumn("contribution", gorm.Expr("contribution - ?", sectShopRenewContributionCost))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectContributionNotEnough
		}

		newExpireAt = sectShopRenewNextExpireAt(lockedUser.ExpireAt, now)
		userRes := tx.Model(&model.User{}).
			Where("id = ? AND abs_user_id = ? AND is_whitelist = ? AND expire_at IS NOT NULL", lockedUser.ID, lockedUser.AbsUserID, false).
			Update("expire_at", newExpireAt)
		if userRes.Error != nil {
			return userRes.Error
		}
		if userRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_SHOP_RENEW_USER_STATE_CHANGED")
		}
		purchase := model.SectShopPurchase{
			SectID:           lockedMember.SectID,
			UserID:           userID,
			ExchangeType:     sectShopRenewExchangeType,
			CostContribution: sectShopRenewContributionCost,
			RewardAmount:     sectShopRenewDays,
			DayKey:           SectDayKey(now),
		}
		if err := createSectShopPurchaseInTx(tx, &purchase); err != nil {
			return err
		}
		claimRes := tx.Model(&model.SectShopRenewClaim{}).
			Where("id = ? AND purchase_id = ?", claim.ID, 0).
			UpdateColumn("purchase_id", purchase.ID)
		if claimRes.Error != nil {
			return claimRes.Error
		}
		if claimRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_SHOP_RENEW_CLAIM_STATE_CHANGED")
		}

		contributionAfter, err = readSectMemberContributionInTx(tx, lockedMember.ID)
		if err != nil {
			return err
		}
		if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       lockedMember.SectID,
			UserID:       userID,
			Delta:        -sectShopRenewContributionCost,
			Reason:       fmt.Sprintf("宗门七日续期，续期 %d 天", sectShopRenewDays),
			RefType:      "sect_shop_renew",
			RefID:        fmt.Sprintf("%s:%d", SectDayKey(now), now.UnixNano()),
			BalanceAfter: contributionAfter,
		}); err != nil {
			return err
		}
		if err := storage.WriteAuditLogInTx(
			tx,
			userID,
			"SECT_SHOP_RENEW",
			fmt.Sprintf("%d", userID),
			-sectShopRenewContributionCost,
			fmt.Sprintf("sect shop direct renew: sect_id=%d days=%d cost_contribution=%d expire_at=%s need_reactivate=%t", lockedMember.SectID, sectShopRenewDays, sectShopRenewContributionCost, newExpireAt.Format(time.RFC3339), lockedUser.IsSuspended && lockedUser.AbsUserID != ""),
		); err != nil {
			return err
		}

		needReactivate = lockedUser.IsSuspended && lockedUser.AbsUserID != ""
		return nil
	})

	if err != nil {
		handleSectRenewError(bot, chatID, userID, err, u.ExpireAt, now)
		return
	}

	if needReactivate {
		if err := lifecycle.ReactivateExpiredAccount(userID); err != nil {
			log.Printf("宗门续期已到账，账号恢复受限或待重试: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, fmt.Sprintf("宗门七日续期已到账，新的到期时间：`%s`。\n账号恢复将自动重试；管理员封禁或播放异常冻结仍须满足解除条件。本次贡献无需重复支付。", newExpireAt.Format("2006-01-02")))
			return
		}
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"宗门 **%s** 七日续期成功。\n消耗贡献：`%d`\n续期天数：`%d`\n新的到期时间：`%s`\n剩余贡献：`%d`\n\n已直接写入当前绑定 ABS 账号。",
		textfmt.EscapeMarkdown(sectName),
		sectShopRenewContributionCost,
		sectShopRenewDays,
		newExpireAt.Format("2006-01-02"),
		contributionAfter,
	))
}

func handleSectRenewError(bot *tgbotapi.BotAPI, chatID int64, userID int64, err error, expireAt *time.Time, now time.Time) {
	switch SectErrorCode(err) {
	case "NOT_IN_SECT":
		telegram.ReplyText(bot, chatID, "你尚未加入宗门。")
	case "USER_NOT_FOUND":
		telegram.ReplyText(bot, chatID, "未找到你的本地档案，无法续期。")
	case "TRIAL_CANNOT_USE_RENEW_CODE":
		telegram.ReplyText(bot, chatID, "试用账号不能使用宗门七日续期。")
	case "ABS_USER_ID_EMPTY":
		telegram.ReplyText(bot, chatID, "当前档案缺少 ABS 用户 ID，无法续期。")
	case "SECT_SHOP_RENEW_PERMANENT":
		telegram.ReplyText(bot, chatID, "永久或白名单账号无需使用宗门续期。")
	case "SECT_SHOP_RENEW_JOINED_TOO_RECENT":
		telegram.ReplyText(bot, chatID, fmt.Sprintf("加入当前宗门满 `%d` 天后才能使用七日续期。", sectShopRenewMinJoinedDays))
	case "SECT_SHOP_RENEW_HISTORY_TOO_LOW":
		telegram.ReplyText(bot, chatID, fmt.Sprintf("历史累计贡献至少需要 `%d`。", sectShopRenewMinTotalContrib))
	case "SECT_SHOP_RENEW_SECT_LIMIT":
		telegram.ReplyText(bot, chatID, "本宗本月七日续期名额已用完。")
	case "SECT_SHOP_RENEW_MONTHLY_LIMIT":
		telegram.ReplyText(bot, chatID, "你本月已使用过宗门七日续期。")
	case "SECT_SHOP_RENEW_EXPIRE_LIMIT":
		remaining := sectShopRenewRemainingDays(expireAt, now)
		telegram.ReplyText(bot, chatID, fmt.Sprintf("当前剩余有效期约 `%d` 天，续期后不能超过当前时间 + `%d` 天。", remaining, sectShopRenewMaxExpireDays))
	case "CONTRIBUTION_NOT_ENOUGH":
		telegram.ReplyText(bot, chatID, fmt.Sprintf("个人贡献不足，需要 `%d` 贡献。", sectShopRenewContributionCost))
	default:
		log.Printf("sect shop renew failed: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "宗门七日续期失败，请稍后再试。")
	}
}
