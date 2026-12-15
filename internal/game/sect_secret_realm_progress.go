package game

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func refreshSectSecretRealmLiveProgress(event model.SectSecretRealmEvent) (model.SectSecretRealmEvent, error) {
	if event.RealmID == "" || event.Status != "active" {
		return event, nil
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		return event, err
	}
	var participants []model.SectSecretRealmParticipant
	if err := storage.DB.Where("realm_id = ?", event.RealmID).Find(&participants).Error; err != nil {
		return event, err
	}

	refreshAt := time.Now()
	processed := make([]bool, len(participants))
	failures := make([]error, len(participants))
	jobs := make(chan int)
	var workers sync.WaitGroup
	// Leave shared ABS capacity for personal queries; each participant keeps
	// its own evidence and writes, and guardian calculation waits for all workers.
	for range min(listeningSyncWorkers-1, len(participants)) {
		workers.Go(func() {
			for i := range jobs {
				processed[i], failures[i] = refreshSectSecretRealmLiveParticipant(&participants[i], event, refreshAt)
			}
		})
	}
	for i := range participants {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	incomplete := false
	for i, err := range failures {
		if err != nil {
			incomplete = true
			log.Printf("宗门秘境实时刷新参与者失败: realm=%s user=%d err=%s", textfmt.FormatPlainValue(event.RealmID), participants[i].UserID, textfmt.FormatPlainError(err))
		}
	}

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		lock := tx.Model(&model.SectSecretRealmEvent{}).Where("realm_id = ? AND status = ?", event.RealmID, "active").UpdateColumn("status", "active")
		if lock.Error != nil {
			return lock.Error
		}
		if lock.RowsAffected != 1 {
			return fmt.Errorf("SECT_SECRET_REALM_EVENT_REFRESH_MISSED")
		}
		for i, p := range participants {
			eligible, err := activityLiveParticipantEligible(tx, p.UserID, p.AbsUserID, event.SectID)
			if err != nil {
				return err
			}
			if !eligible {
				processed[i], failures[i] = false, nil
			}
		}
		incomplete = countActivityFailures(failures) > 0
		eligibleParticipants := make([]model.SectSecretRealmParticipant, 0, len(participants))
		for i := range participants {
			if processed[i] || failures[i] != nil {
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

		totalDeltaHours := 0.0
		totalPoints := 0
		totalContribution := 0
		totalPrestige := 0
		totalDrops := 0
		for i := range participants {
			p := &participants[i]
			if failures[i] != nil && p.GuardianBonusPercent == guardianBonusPercent {
				// Keep the saved preview only while its shared bonus is unchanged.
				// A different guardian must reprice even failed samples using their
				// last saved listening progress, without another ABS request.
				totalDeltaHours += p.DeltaHours
				totalPoints += p.RewardPoints
				totalContribution += p.RewardContribution
				totalPrestige += p.RewardPrestige
				totalDrops += p.RewardDropQuantity
				continue
			}
			if !processed[i] && failures[i] == nil {
				if err := clearSectSecretRealmParticipantComputedRewardInTx(tx, *p, "ineligible_for_live_preview"); err != nil {
					return err
				}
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

			res := tx.Model(&model.SectSecretRealmParticipant{}).
				Where("id = ? AND EXISTS (SELECT 1 FROM sect_secret_realm_events WHERE realm_id = ? AND status = ?)", p.ID, event.RealmID, "active").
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
				return res.Error
			}
			if res.RowsAffected != 1 {
				return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_REFRESH_MISSED")
			}

			totalDeltaHours += p.DeltaHours
			totalPoints += p.RewardPoints
			totalContribution += p.RewardContribution
			totalPrestige += p.RewardPrestige
			totalDrops += p.RewardDropQuantity
		}

		completedAt := time.Now()
		event.LiveRefreshedAt = &completedAt
		event.LiveRefreshIncomplete = incomplete
		if inActivityClosingSampleWindow(event.EndAt, refreshAt) {
			event.ClosingSampleStartedAt = &refreshAt
		}
		// Entry can commit while ABS sampling is in flight. Count the committed
		// rows in this publication transaction instead of restoring the old list.
		var participantCount int64
		if err := tx.Model(&model.SectSecretRealmParticipant{}).Where("realm_id = ?", event.RealmID).Count(&participantCount).Error; err != nil {
			return err
		}
		event.ParticipantCount = int(participantCount)
		event.TotalDeltaHours = totalDeltaHours
		event.TotalRewardPoints = totalPoints
		event.TotalRewardContribution = totalContribution
		event.TotalRewardPrestige = totalPrestige
		event.TotalRewardDrops = totalDrops

		res := tx.Model(&model.SectSecretRealmEvent{}).
			Where("realm_id = ? AND status = ?", event.RealmID, "active").
			Updates(map[string]interface{}{
				"live_refreshed_at":         completedAt,
				"live_refresh_incomplete":   incomplete,
				"closing_sample_started_at": event.ClosingSampleStartedAt,
				"participant_count":         event.ParticipantCount,
				"total_delta_hours":         event.TotalDeltaHours,
				"total_reward_points":       event.TotalRewardPoints,
				"total_reward_contribution": event.TotalRewardContribution,
				"total_reward_prestige":     event.TotalRewardPrestige,
				"total_reward_drops":        event.TotalRewardDrops,
				"guardian_user_id":          event.GuardianUserID,
				"guardian_name":             event.GuardianName,
				"guardian_major_realm":      event.GuardianMajorRealm,
				"guardian_minor_realm":      event.GuardianMinorRealm,
				"guardian_bonus_percent":    event.GuardianBonusPercent,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SECT_SECRET_REALM_EVENT_REFRESH_MISSED")
		}

		return nil
	})
	log.Printf("秘境刷新完成: realm=%s participants=%d failures=%d duration_ms=%d", textfmt.FormatPlainValue(event.RealmID), len(participants), countActivityFailures(failures), time.Since(refreshAt).Milliseconds())
	return event, err
}

func sectSecretRealmCultivationSnapshot(userID int64) (int, int) {
	cul := GetOrCreateCultivation(userID)
	if cul == nil {
		return 0, 1
	}
	return cul.MajorRealm, cul.MinorRealm
}

func sectSecretRealmOpenErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrNotInSect):
		return "NOT_IN_SECT"
	case errors.Is(err, storage.ErrSectNoPermission):
		return "NO_PERMISSION"
	case errors.Is(err, storage.ErrSectSecretRealmAlreadyActive):
		return "REALM_ALREADY_ACTIVE"
	case errors.Is(err, storage.ErrSectSecretRealmWeeklyLimit):
		return "REALM_WEEKLY_LIMIT"
	case errors.Is(err, storage.ErrSectFundsNotEnough):
		return "FUNDS_NOT_ENOUGH"
	case err != nil:
		return storage.FallbackBusinessErrorCode(err)
	default:
		return ""
	}
}

func sectSecretRealmWeeklyOpenWindow(now time.Time) (time.Time, time.Time) {
	start := SectWeekStart(now)
	return start, start.AddDate(0, 0, 7)
}

func countSectSecretRealmWeeklyOpenTx(tx *gorm.DB, sectID int64, now time.Time) (int64, error) {
	if tx == nil {
		tx = storage.DB
	}
	if tx == nil || sectID == 0 {
		return 0, nil
	}

	start, end := sectSecretRealmWeeklyOpenWindow(now)
	var count int64
	err := tx.Model(&model.SectSecretRealmEvent{}).
		Where("sect_id = ? AND created_at >= ? AND created_at < ?", sectID, start, end).
		Count(&count).Error
	return count, err
}

func getActiveSectSecretRealmTxChecked(tx *gorm.DB, sectID int64, now time.Time) (model.SectSecretRealmEvent, error) {
	if tx == nil {
		tx = storage.DB
	}
	if tx == nil {
		return model.SectSecretRealmEvent{}, fmt.Errorf("SECT_SECRET_REALM_DB_UNAVAILABLE")
	}

	var event model.SectSecretRealmEvent
	err := tx.Where("sect_id = ? AND status = ? AND start_at <= ? AND end_at > ?", sectID, "active", now, now).
		Order("start_at DESC").
		First(&event).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.SectSecretRealmEvent{}, storage.ErrSectSecretRealmNotActive
		}
		return model.SectSecretRealmEvent{}, err
	}

	return event, nil
}

func canJoinSectSecretRealmAt(event model.SectSecretRealmEvent, now time.Time) bool {
	if event.RealmID == "" || event.Status != "active" {
		return false
	}
	return !now.Before(event.StartAt) && now.Before(event.EndAt)
}

func getActiveOrLatestSectSecretRealmChecked(sectID int64, now time.Time) (model.SectSecretRealmEvent, error) {
	if event, err := getActiveSectSecretRealmTxChecked(storage.DB, sectID, now); err == nil {
		return event, nil
	} else if !errors.Is(err, storage.ErrSectSecretRealmNotActive) {
		return model.SectSecretRealmEvent{}, err
	}
	if storage.DB == nil {
		return model.SectSecretRealmEvent{}, fmt.Errorf("SECT_SECRET_REALM_DB_UNAVAILABLE")
	}

	var event model.SectSecretRealmEvent
	err := storage.DB.Where("sect_id = ?", sectID).
		Order("start_at DESC").
		First(&event).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.SectSecretRealmEvent{}, storage.ErrSectSecretRealmNotActive
		}
		return model.SectSecretRealmEvent{}, err
	}

	return event, nil
}

func refreshActiveSectSecretRealms(bot *tgbotapi.BotAPI, now time.Time) {
	var events []model.SectSecretRealmEvent
	if err := storage.DB.Where("status = ? AND start_at <= ? AND end_at > ?", "active", now, now).Find(&events).Error; err != nil {
		log.Printf("⚠️ 查询进行中宗门秘境失败，已跳过本轮实时刷新: now=%s err=%s", textfmt.FormatPlainValue(now.Format(time.RFC3339)), textfmt.FormatPlainError(err))
		return
	}

	runActivityEventBatch(len(events), func(i int) {
		event := events[i]
		if !sectSecretRealmLiveRefreshDue(event, now) {
			return
		}
		refreshed, ran, err := tryRefreshSectSecretRealmLiveProgress(event)
		if !ran {
			return
		}
		if err != nil {
			log.Printf("⚠️ 宗门秘境实时刷新失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
			return
		}
		ensureSectSecretRealmLiveBoard(bot, refreshed)
	})
}

func replySectSecretRealmMemberReadFailure(bot *tgbotapi.BotAPI, chatID int64, userID int64, action string, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 您当前没有加入宗门。")
		return
	}
	log.Printf("⚠️ 宗门秘境%s成员档案读取失败: user=%d err=%s", textfmt.FormatPlainValue(action), userID, textfmt.FormatPlainError(err))
	telegram.ReplyText(bot, chatID, "❌ 宗门成员档案读取失败，请稍后重试。")
}

func replySectSecretRealmSectReadFailure(bot *tgbotapi.BotAPI, chatID int64, userID int64, sectID int64, action string, err error) {
	log.Printf("⚠️ 宗门秘境%s宗门档案读取失败: sect=%d user=%d err=%s", textfmt.FormatPlainValue(action), sectID, userID, textfmt.FormatPlainError(err))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 宗门档案异常。")
		return
	}
	telegram.ReplyText(bot, chatID, "❌ 宗门档案读取失败，请稍后重试。")
}
