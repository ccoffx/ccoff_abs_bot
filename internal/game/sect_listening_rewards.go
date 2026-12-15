package game

import (
	"errors"
	"fmt"
	"log"
	"math"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func AwardSectContributionInTx(tx *gorm.DB, userID int64, delta int, reason string, refType string, refID string) error {
	if tx == nil || userID == 0 || delta <= 0 {
		return nil
	}

	var member model.SectMember
	if err := tx.Where("user_id = ?", userID).First(&member).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}

	var sect model.Sect
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ?", member.SectID).
		First(&sect).Error; err != nil {
		return err
	}

	sectUpdate := tx.Model(&model.Sect{}).
		Where("id = ?", member.SectID).
		Updates(map[string]interface{}{
			"prestige": gorm.Expr("prestige + ?", delta),
		})
	if sectUpdate.Error != nil {
		return sectUpdate.Error
	}
	if sectUpdate.RowsAffected == 0 {
		return fmt.Errorf("SECT_CONTRIBUTION_SECT_PRESTIGE_UPDATE_MISSED")
	}

	memberUpdate := tx.Model(&model.SectMember{}).
		Where("id = ?", member.ID).
		Updates(map[string]interface{}{
			"contribution":        gorm.Expr("contribution + ?", delta),
			"weekly_contribution": gorm.Expr("weekly_contribution + ?", delta),
		})
	if memberUpdate.Error != nil {
		return memberUpdate.Error
	}
	if memberUpdate.RowsAffected == 0 {
		return fmt.Errorf("SECT_MEMBER_CONTRIBUTION_UPDATE_MISSED")
	}

	var updatedMember model.SectMember
	if err := tx.Select("id", "contribution").
		Where("id = ?", member.ID).
		First(&updatedMember).Error; err != nil {
		return err
	}

	return createSectContributionLogInTx(tx, &model.SectContributionLog{
		SectID:       member.SectID,
		UserID:       userID,
		Delta:        delta,
		Reason:       sectContributionLogReason(reason),
		RefType:      refType,
		RefID:        refID,
		BalanceAfter: updatedMember.Contribution,
	})
}

type sectDailyTaskStatus struct {
	Key          string
	Name         string
	Completed    bool
	ProgressText string
}

const (
	sectTaskSignIn = "sign_in"
	sectTaskListen = "listen_1h"
	sectTaskDonate = "donate_1"

	sectDailyTaskDonateTarget = 1

	sectDailyTaskRewardContribution = 3
	sectDailyTaskRewardPrestige     = 3

	SectWeeklySignTarget       = 30
	SectWeeklyListenHourTarget = 60
	SectWeeklyTaskTarget       = 20

	sectWeeklyExcessPercentCap   = 200
	sectWeeklyExcessFundsRate    = 0.8
	sectWeeklyExcessPrestigeRate = 0.3

	sectMaxRawListeningSecondsPerDay = 24 * 3600
	// Both ordinary and whitelisted users reach 8 base hours at 15h and 8.5
	// at 18h. Retreats can reach the same daily limit earlier, never exceed it.
	sectMidListeningHourRate    = 1.6 / 7.0
	sectLateListeningHourRate   = 0.5 / 3.0
	sectDailyCultivationHourCap = 8.5
)

type sectWeeklyTaskStats struct {
	WeekKey        string
	WeekStart      time.Time
	SignCount      int64
	ListenHours    float64
	TaskClaimCount int64
}

type sectWeeklyTaskReward struct {
	AchievedCount      int
	ExcessPercentTotal int
	BaseFunds          int
	BasePrestige       int
	ExcessFunds        int
	ExcessPrestige     int
	Funds              int
	Prestige           int
}

type SectWeeklyTaskSettlementResult struct {
	SectID   int64
	SectName string
	Stats    sectWeeklyTaskStats
	Reward   sectWeeklyTaskReward
}

func SectDayKey(t time.Time) string {
	loc := time.FixedZone("CST", 8*3600)
	return t.In(loc).Format("2006-01-02")
}

func calculateSectEffectiveHoursFromSeconds(seconds float64) float64 {
	if seconds <= 0 {
		return 0
	}
	if seconds > sectMaxRawListeningSecondsPerDay {
		seconds = sectMaxRawListeningSecondsPerDay
	}

	dailyHours := seconds / 3600.0

	if dailyHours <= 4.0 {
		return dailyHours
	}

	if dailyHours <= 8.0 {
		return 4.0 + (dailyHours-4.0)*sectEffectiveHourRate(4, false)
	}

	if dailyHours <= 15.0 {
		return 6.4 + (dailyHours-8.0)*sectEffectiveHourRate(8, false)
	}

	return 8.0 + (math.Min(dailyHours, 18.0)-15.0)*sectLateListeningHourRate
}

func calculateSectEffectiveHoursFromSecondsWithRetreat(seconds float64, retreatSeconds float64) float64 {
	if seconds <= 0 {
		return 0
	}
	if seconds > sectMaxRawListeningSecondsPerDay {
		seconds = sectMaxRawListeningSecondsPerDay
	}
	if retreatSeconds <= 0 {
		return calculateSectEffectiveHoursFromSeconds(seconds)
	}
	if retreatSeconds > seconds {
		retreatSeconds = seconds
	}

	hours := seconds / 3600.0
	retreatStartHours := (seconds - retreatSeconds) / 3600.0
	total := 0.0
	fullHours := int(math.Ceil(hours))
	for i := 0; i < fullHours; i++ {
		segmentStart := float64(i)
		segmentEnd := math.Min(float64(i+1), hours)
		if segmentEnd <= segmentStart {
			continue
		}
		segmentHours := segmentEnd - segmentStart
		normalRate := sectEffectiveHourRate(segmentStart, false)
		retreatRate := sectEffectiveHourRate(segmentStart, true)
		retreatHours := 0.0
		retreatStart := math.Max(segmentStart, retreatStartHours)
		if retreatStart < segmentEnd {
			retreatHours = segmentEnd - retreatStart
		}
		total += retreatHours*retreatRate + (segmentHours-retreatHours)*normalRate
	}

	return math.Min(total, sectDailyCultivationHourCap)
}

func sectEffectiveHourRate(hourStart float64, retreat bool) float64 {
	if hourStart < 4.0 {
		return 1.0
	}
	if hourStart < 8.0 {
		if retreat {
			return 0.80
		}
		return 0.60
	}
	if hourStart < 15.0 {
		if retreat {
			return 0.30
		}
		return sectMidListeningHourRate
	}
	if hourStart < 18.0 {
		return sectLateListeningHourRate
	}
	return 0
}

func calculateEffectiveCultivationHoursFromABSDays(days map[string]float64) float64 {
	effectiveTotalHours := 0.0
	today := SectDayKey(time.Now())
	for day, dailySeconds := range days {
		if !validDailyListeningDayKey(day) || day > today {
			continue
		}
		effectiveTotalHours += calculateSectEffectiveHoursFromSeconds(dailySeconds)
	}
	return effectiveTotalHours
}

func calculateSectRetreatBonusHours(rawSeconds float64, baseRawSeconds float64) float64 {
	rawSeconds = cappedListeningSeconds(rawSeconds)
	baseRawSeconds = cappedListeningSeconds(baseRawSeconds)
	if rawSeconds <= baseRawSeconds {
		return 0
	}
	retreatSeconds := rawSeconds - baseRawSeconds
	withRetreat := calculateSectEffectiveHoursFromSecondsWithRetreat(rawSeconds, retreatSeconds)
	normal := calculateSectEffectiveHoursFromSeconds(rawSeconds)
	bonus := withRetreat - normal
	if bonus < 0 {
		return 0
	}
	return bonus
}

func calculateSectRetreatBonusHoursForRecord(rawSeconds float64, baseRawSeconds float64, durationSeconds float64) float64 {
	if durationSeconds <= 0 {
		return 0
	}
	baseRawSeconds = cappedListeningSeconds(baseRawSeconds)
	maxRetreatRawSeconds := cappedListeningSeconds(baseRawSeconds + durationSeconds)
	rawForRetreat := math.Min(cappedListeningSeconds(rawSeconds), maxRetreatRawSeconds)
	return calculateSectRetreatBonusHours(rawForRetreat, baseRawSeconds)
}

// dailySectCaveRetreatBonusHours uses each retreat's stored daily progress
// (including pre-upgrade evidence) and enforces the shared daily cap.
func dailySectCaveRetreatBonusHours(stat model.DailyListeningStat, retreats []model.SectCaveRetreat) float64 {
	day, err := time.ParseInLocation("2006-01-02", stat.DayKey, storage.DailyOperationsLocation)
	if err != nil {
		return 0
	}
	endOfDay := day.AddDate(0, 0, 1)
	total := 0.0
	for _, retreat := range retreats {
		start, end := retreat.StartAt, retreat.EndAt
		if start.Before(day) {
			start = day
		}
		if end.After(endOfDay) {
			end = endOfDay
		}
		if !end.After(start) {
			continue
		}
		base := 0.0
		if SectDayKey(retreat.StartAt) == stat.DayKey {
			base = retreat.BaseRawSeconds
		}
		legacySeconds, err := provenSectRetreatSecondsForDay(retreat, day)
		snapshotSeconds, snapshotErr := sectRetreatSnapshotSecondsForDay(retreat, day)
		if err = errors.Join(err, snapshotErr); err != nil {
			log.Printf("闭关听书快照读取失败: %s", textfmt.FormatPlainError(err))
			// Evidence cannot safely reconstruct any retreat component on this day.
			// Freeze the whole component, avoiding double counting valid retreats.
			if stat.CultivationApplied && stat.AppliedEligible {
				return math.Max(0, stat.AppliedBaseHours-stat.AppliedEffectiveHours)
			}
			return 0
		}
		legacySeconds = min(legacySeconds, max(0, stat.BonusListeningSeconds()-base))
		raw := base + legacySeconds + snapshotSeconds
		total += calculateSectRetreatBonusHoursForRecord(raw, base, end.Sub(start).Seconds())
	}
	return math.Min(total, math.Max(0, sectDailyCultivationHourCap-stat.EffectiveHours))
}

func ActiveSectCaveRetreatBonusHours(userID int64, now time.Time) float64 {
	if storage.DB == nil || userID == 0 {
		return 0
	}
	stat, ok := getTodayDailyListeningStat(userID, now)
	if !ok {
		return 0
	}
	startOfDay, endOfDay := sectDayRange(now)
	var retreats []model.SectCaveRetreat
	if err := storage.DB.Where("user_id = ? AND start_at < ? AND end_at > ?", userID, endOfDay, startOfDay).
		Find(&retreats).Error; err != nil {
		log.Printf("宗门洞府闭关记录读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		return 0
	}
	return dailySectCaveRetreatBonusHours(stat, retreats)
}
