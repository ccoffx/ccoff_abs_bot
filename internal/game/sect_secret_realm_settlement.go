package game

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/background"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func handleSettleSectSecretRealmCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "结算", err)
		return
	}

	if !canOperateSectSecretRealm(member.Role) {
		telegram.ReplyText(bot, chatID, "❌ 只有宗主或长老可以结算宗门秘境。")
		return
	}

	var event model.SectSecretRealmEvent
	if err := storage.DB.Where("sect_id = ? AND status = ?", member.SectID, "active").
		Order("start_at DESC").
		First(&event).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "📜 当前没有可结算的宗门秘境。")
		} else {
			log.Printf("⚠️ 宗门秘境手动结算活动读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "📜 宗门秘境结算状态暂时读取失败，请稍后重试。")
		}
		return
	}

	if time.Now().Before(event.EndAt) {
		remaining := int(time.Until(event.EndAt).Minutes())
		if remaining < 1 {
			remaining = 1
		}
		telegram.ReplyText(bot, chatID, fmt.Sprintf("⏳ 秘境尚未关闭，约 `%d` 分钟后可结算。", remaining))
		return
	}

	result := background.Submit("sect_realm_settle:"+event.RealmID, func() { settleSectSecretRealm(bot, event.RealmID, chatID) })
	replyBackgroundSubmission(bot, chatID, result, "秘境结算")
}

func settleExpiredSectSecretRealms(bot *tgbotapi.BotAPI, now time.Time) {
	recoverStaleSectSecretRealmSettlements(now)

	var events []model.SectSecretRealmEvent
	if err := storage.DB.Where("status IN ? AND end_at <= ?", []string{"active", "settling"}, now).Find(&events).Error; err != nil {
		log.Printf("⚠️ 查询到期宗门秘境失败，已跳过本轮结算扫描: now=%s err=%s", textfmt.FormatPlainValue(now.Format(time.RFC3339)), textfmt.FormatPlainError(err))
		return
	}

	runActivityEventBatch(len(events), func(i int) { settleSectSecretRealm(bot, events[i].RealmID, 0) })
}

func recoverStaleSectSecretRealmSettlements(now time.Time) {
	if storage.DB == nil {
		return
	}
	cutoff := now.Add(-sectSecretRealmSettlementStaleAfter)
	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("status = ? AND updated_at < ? AND settled_at IS NULL", "settling", cutoff).
		Update("status", "active")
	if res.Error != nil {
		log.Printf("宗门秘境 settling 恢复扫描失败: cutoff=%s err=%s", textfmt.FormatPlainValue(cutoff.Format(time.RFC3339)), textfmt.FormatPlainError(res.Error))
		return
	}
	if res.RowsAffected > 0 {
		log.Printf("宗门秘境 settling 已恢复为 active: count=%d cutoff=%s", res.RowsAffected, textfmt.FormatPlainValue(cutoff.Format(time.RFC3339)))
	}
}

func settleSectSecretRealm(bot *tgbotapi.BotAPI, realmID string, fallbackChatID int64) {
	// Scheduled settlements have no requester. Manual submissions must receive
	// an outcome even when settlement exits before publishing its announcement.
	outcome := "❌ 宗门秘境结算未完成，请稍后重试；如持续失败，请联系管理员。"
	requesterNotified := false
	defer func() {
		if fallbackChatID != 0 && !requesterNotified {
			telegram.ReplyText(bot, fallbackChatID, outcome)
		}
	}()
	if !sectSecretRealmLiveRefreshMu.TryRLock() {
		outcome = "⏳ 宗门秘境正在刷新，暂时无法结算，请稍后重试。"
		return
	}
	defer sectSecretRealmLiveRefreshMu.RUnlock()
	release, ok := tryActivityEventTurn("realm:" + realmID)
	if !ok {
		outcome = "⏳ 宗门秘境正在处理中，请稍后查看 `宗门秘境排行`。"
		return
	}
	defer release()
	batchAt := time.Now()
	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("realm_id = ? AND status IN ?", realmID, []string{"active", "settling"}).
		Update("status", "settling")

	if res.Error != nil {
		return
	}
	if res.RowsAffected == 0 {
		// A scheduled settlement may finish while a manual request is queued.
		var current model.SectSecretRealmEvent
		if err := storage.DB.Where("realm_id = ?", realmID).First(&current).Error; err == nil && current.Status == "settled" {
			outcome = "✅ 宗门秘境结算完成，请发送 `宗门秘境排行` 查看结果。"
		}
		return
	}

	var event model.SectSecretRealmEvent
	if err := storage.DB.Where("realm_id = ?", realmID).First(&event).Error; err != nil {
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}
	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}

	var participants []model.SectSecretRealmParticipant
	if err := storage.DB.Where("realm_id = ?", realmID).Find(&participants).Error; err != nil {
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}

	settledAt := time.Now()
	snapshotErrors := runListeningSyncBatch(len(participants), func(i int) error {
		p := &participants[i]
		var current model.User
		if err := storage.DB.Where("telegram_id = ?", p.UserID).First(&current).Error; err != nil {
			return err
		}
		if current.Status != "active" || p.AbsUserID == "" || current.AbsUserID != p.AbsUserID {
			return nil
		}
		var membership int64
		if err := storage.DB.Model(&model.SectMember{}).Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).Count(&membership).Error; err != nil {
			return err
		}
		if membership == 0 {
			return nil
		}
		_, _, err := sectSecretRealmListeningSeconds(p, event, p.AbsUserID, batchAt)
		return err
	})
	processed := make(map[uint]bool, len(participants))
	for i := range participants {
		p := &participants[i]

		var u model.User
		if err := storage.DB.Where("telegram_id = ?", p.UserID).First(&u).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				rollbackSectSecretRealmSettlement(realmID, fmt.Errorf("SECT_SECRET_REALM_USER_READ_FAILED user=%d: %w", p.UserID, err))
				return
			}
			if err := clearSectSecretRealmParticipantComputedReward(*p, "user_not_found"); err != nil {
				rollbackSectSecretRealmSettlement(realmID, err)
				return
			}
			continue
		}
		if strings.TrimSpace(u.AbsUserID) == "" || u.Status != "active" {
			if err := clearSectSecretRealmParticipantComputedReward(*p, "abs_unbound"); err != nil {
				rollbackSectSecretRealmSettlement(realmID, err)
				return
			}
			continue
		}

		var membership int64
		if err := storage.DB.Model(&model.SectMember{}).Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).Count(&membership).Error; err != nil {
			rollbackSectSecretRealmSettlement(realmID, err)
			return
		}
		if membership == 0 || p.AbsUserID == "" || p.AbsUserID != u.AbsUserID {
			if err := clearSectSecretRealmParticipantComputedReward(*p, "membership_or_binding_changed"); err != nil {
				rollbackSectSecretRealmSettlement(realmID, err)
				return
			}
			continue
		}
		if snapshotErrors[i] != nil || !p.ListeningSnapshot.Finalized {
			rollbackSectSecretRealmSettlement(realmID, fmt.Errorf("SECT_SECRET_REALM_FINAL_SNAPSHOT_FAILED: %v", snapshotErrors[i]))
			return
		}
		seconds := p.ListeningSnapshot.Seconds
		p.MajorRealm, p.MinorRealm = sectSecretRealmCultivationSnapshot(p.UserID)
		p.FinalHours = p.BaseHours
		if total, ok := secretRealmCultivationTotal(p.UserID); ok {
			p.FinalHours = total
		}
		p.FinalRawSeconds = p.BaseRawSeconds + seconds
		detail := CalculateSectSecretRealmRawDeltaDetail(p.BaseRawSeconds, p.FinalRawSeconds, p.CreatedAt, event.StartAt, event.EndAt, settledAt)
		p.ObservedRawDeltaSeconds = detail.ObservedDeltaSeconds
		p.WallClockCapSeconds = detail.WallClockCapSeconds
		p.RawDeltaSeconds = seconds
		p.RawCapped = detail.WasCapped
		if detail.WasCapped && detail.ObservedDeltaSeconds > detail.DeltaSeconds {
			log.Printf("⚠️ 宗门秘境听书增量被墙钟封顶: realm=%s user=%d observed_seconds=%.0f cap_seconds=%.0f used_seconds=%.0f", textfmt.FormatPlainValue(realmID), p.UserID, detail.ObservedDeltaSeconds, detail.WallClockCapSeconds, detail.DeltaSeconds)
		}

		processed[p.ID] = true
	}

	eligibleParticipants := make([]model.SectSecretRealmParticipant, 0, len(participants))
	for i := range participants {
		if processed[participants[i].ID] {
			eligibleParticipants = append(eligibleParticipants, participants[i])
		}
	}

	guardian, guardianBonusPercent := sectSecretRealmGuardianForProfile(eligibleParticipants, profile)
	event.GuardianBonusPercent = guardianBonusPercent
	if guardian.UserID != 0 {
		event.GuardianUserID = guardian.UserID
		event.GuardianName = guardian.UserName
		event.GuardianMajorRealm = guardian.MajorRealm
		event.GuardianMinorRealm = guardian.MinorRealm
	} else {
		event.GuardianUserID = 0
		event.GuardianName = ""
		event.GuardianMajorRealm = 0
		event.GuardianMinorRealm = 0
	}

	rewardParticipants := make([]model.SectSecretRealmParticipant, 0, len(eligibleParticipants))
	for i := range participants {
		p := &participants[i]
		if !processed[p.ID] {
			continue
		}
		p.SuppressedHours = calculateSectSecretRealmSuppressedHoursForProfile(p.RawDeltaSeconds, profile)
		p.DeltaHours = applySectSecretRealmHourBonus(p.SuppressedHours, guardianBonusPercent)

		p.GuardianBonusPercent = guardianBonusPercent
		multiplier := SectSecretRealmRewardMultiplierForProfile(p.MajorRealm, profile)
		p.PointBonusPercent = sectSecretRealmPointRealmBonusForProfile(p.MajorRealm, profile)
		p.ContributionBonusPercent = multiplier.ContributionPercent - 100
		p.PrestigeBonusPercent = multiplier.PrestigePercent - 100
		p.RewardPoints, p.RewardContribution, p.RewardPrestige = calculateSectSecretRealmRewardsForProfile(p.DeltaHours, p.MajorRealm, profile)
		p.RewardDropItem, p.RewardDropQuantity = sectSecretRealmDropForParticipantWithProfile(event.RealmID, p.UserID, p.MajorRealm, p.DeltaHours, profile)

		res := storage.DB.Model(&model.SectSecretRealmParticipant{}).
			Where("id = ?", p.ID).
			Updates(map[string]interface{}{
				"major_realm":                p.MajorRealm,
				"minor_realm":                p.MinorRealm,
				"final_hours":                p.FinalHours,
				"final_raw_seconds":          p.FinalRawSeconds,
				"observed_raw_delta_seconds": p.ObservedRawDeltaSeconds,
				"wall_clock_cap_seconds":     p.WallClockCapSeconds,
				"raw_delta_seconds":          p.RawDeltaSeconds,
				"suppressed_hours":           p.SuppressedHours,
				"delta_hours":                p.DeltaHours,
				"raw_capped":                 p.RawCapped,
				"reward_points":              p.RewardPoints,
				"reward_contribution":        p.RewardContribution,
				"reward_prestige":            p.RewardPrestige,
				"point_bonus_percent":        p.PointBonusPercent,
				"contribution_bonus_percent": p.ContributionBonusPercent,
				"prestige_bonus_percent":     p.PrestigeBonusPercent,
				"guardian_bonus_percent":     p.GuardianBonusPercent,
				"reward_drop_item":           p.RewardDropItem,
				"reward_drop_quantity":       p.RewardDropQuantity,
			})
		if res.Error != nil {
			rollbackSectSecretRealmSettlement(realmID, res.Error)
			return
		}
		if res.RowsAffected == 0 {
			rollbackSectSecretRealmSettlement(realmID, fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_FINAL_UPDATE_MISSED"))
			return
		}
		rewardParticipants = append(rewardParticipants, *p)
	}

	event.ParticipantCount = len(participants)
	if err := grantSectSecretRealmRewards(event, rewardParticipants); err != nil {
		log.Printf("❌ 宗门秘境奖励结算失败: realm=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainError(err))
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}

	outcome = "✅ 宗门秘境结算完成，请发送 `宗门秘境排行` 查看结果。"
	requesterNotified = sendSectSecretRealmSettlement(bot, event, fallbackChatID) == fallbackChatID
}

func clearSectSecretRealmParticipantComputedReward(p model.SectSecretRealmParticipant, reason string) error {
	return clearSectSecretRealmParticipantComputedRewardInTx(storage.DB, p, reason)
}

func clearSectSecretRealmParticipantComputedRewardInTx(tx *gorm.DB, p model.SectSecretRealmParticipant, reason string) error {
	if p.ID == 0 || p.RealmID == "" {
		return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_INVALID")
	}
	res := tx.Model(&model.SectSecretRealmParticipant{}).
		Where("id = ? AND realm_id = ? AND user_id = ?", p.ID, p.RealmID, p.UserID).
		Updates(map[string]interface{}{
			"final_hours":                p.BaseHours,
			"final_raw_seconds":          p.BaseRawSeconds,
			"observed_raw_delta_seconds": 0,
			"wall_clock_cap_seconds":     0,
			"raw_delta_seconds":          0,
			"suppressed_hours":           0,
			"delta_hours":                0,
			"raw_capped":                 false,
			"reward_points":              0,
			"reward_contribution":        0,
			"reward_prestige":            0,
			"point_bonus_percent":        0,
			"contribution_bonus_percent": 0,
			"prestige_bonus_percent":     0,
			"guardian_bonus_percent":     0,
			"reward_drop_item":           "",
			"reward_drop_quantity":       0,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_CLEAR_REWARD_MISSED")
	}
	log.Printf("sect secret realm settlement excluded participant: realm=%s user=%d reason=%s", textfmt.FormatPlainValue(p.RealmID), p.UserID, textfmt.FormatPlainValue(reason))
	return nil
}

func rollbackSectSecretRealmSettlement(realmID string, reason error) {
	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("realm_id = ? AND status = ?", realmID, "settling").
		Update("status", "active")
	if res.Error != nil {
		log.Printf("⚠️ 宗门秘境结算回滚 active 失败: realm=%s reason=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainValue(textfmt.FormatPlainError(reason)), textfmt.FormatPlainError(res.Error))
		return
	}
	if res.RowsAffected == 0 {
		log.Printf("⚠️ 宗门秘境结算回滚 active 未命中: realm=%s reason=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainValue(textfmt.FormatPlainError(reason)))
		return
	}
	log.Printf("↩️ 宗门秘境结算已回滚 active: realm=%s reason=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainValue(textfmt.FormatPlainError(reason)))
}
