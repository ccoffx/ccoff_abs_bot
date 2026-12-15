package game

import (
	"errors"
	"fmt"
	"log"
	"math"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/realm"
	"ccoff-abs-bot/internal/storage"
)

func getActiveWorldBossChecked() (model.WorldBossEvent, error) {
	if storage.DB == nil {
		return model.WorldBossEvent{}, fmt.Errorf("WORLD_BOSS_DB_UNAVAILABLE")
	}

	var event model.WorldBossEvent
	now := time.Now()
	err := storage.DB.Where("status = ? AND start_at <= ? AND end_at > ?", "active", now, now).
		Order("start_at DESC").
		First(&event).Error
	if err != nil {
		return model.WorldBossEvent{}, err
	}
	return event, nil
}

func getActiveOrLatestWorldBossChecked() (model.WorldBossEvent, error) {
	if event, err := getActiveWorldBossChecked(); err == nil {
		return event, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return model.WorldBossEvent{}, err
	}
	if storage.DB == nil {
		return model.WorldBossEvent{}, fmt.Errorf("WORLD_BOSS_DB_UNAVAILABLE")
	}

	var event model.WorldBossEvent
	err := storage.DB.Order("start_at DESC").First(&event).Error
	if err != nil {
		return model.WorldBossEvent{}, err
	}
	return event, nil
}

func calculateWorldBossDamage(deltaHours float64, maxDeltaHours float64) (float64, float64, float64) {
	if deltaHours < 0 {
		deltaHours = 0
	}
	if maxDeltaHours < 0 {
		maxDeltaHours = 0
	}
	if deltaHours > maxDeltaHours {
		deltaHours = maxDeltaHours
	}

	baseDamage := deltaHours * worldBossActualDamagePerHour
	multiplier := 1.0
	damage := baseDamage
	if damage < 0 {
		damage = 0
	}

	return damage, baseDamage, multiplier
}

func getWorldBossCultivationDamageBonusChecked(userID int64) (float64, error) {
	var cul model.Cultivation
	if err := storage.DB.Where("user_id = ?", userID).First(&cul).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, err
	}
	SyncCultivationRealm(&cul)
	return calculateWorldBossCultivationDamageBonus(cul.MajorRealm, cul.MinorRealm), nil
}

func calculateWorldBossCultivationDamageBonus(major int, minor int) float64 {
	if major <= 0 {
		return 0
	}
	if minor < 1 {
		minor = 1
	}
	count := realm.StageCount(major)
	if count == 0 {
		return 0
	}
	if minor > count {
		minor = count
	}
	// 每个大境界仍占原先四阶段的总加成，按实际星/转/阶细分。
	stage := float64((major-1)*4) + 4*float64(minor)/float64(count)
	bonus := stage * worldBossCultivationBonusPerStage
	if bonus > worldBossCultivationBonusCap {
		return worldBossCultivationBonusCap
	}
	return bonus
}

func getWorldBossSectDamageBonusChecked(userID int64) (float64, error) {
	level, err := getSectTechnologyLevelByUserChecked(userID, SectTechBossDamageBonus)
	if err != nil {
		return 0, err
	}
	if level <= 0 {
		return 0, nil
	}
	return float64(level) * 0.02, nil
}

func ApplyWorldBossDamageBonusesChecked(userID int64, baseDamage float64) (float64, float64, error) {
	if baseDamage <= 0 {
		return 0, 1, nil
	}
	cultivationBonus, err := getWorldBossCultivationDamageBonusChecked(userID)
	if err != nil {
		return 0, 1, err
	}
	sectBonus, err := getWorldBossSectDamageBonusChecked(userID)
	if err != nil {
		return 0, 1, err
	}
	multiplier := 1 + cultivationBonus + sectBonus
	damage := baseDamage * multiplier
	if damage < 0 {
		return 0, multiplier, nil
	}
	return roundWorldBossDamage(damage), multiplier, nil
}

func roundWorldBossDamage(damage float64) float64 {
	return math.Round(damage*100) / 100
}

func calculateWorldBossDamageWindowHours(p model.WorldBossParticipant, event model.WorldBossEvent, now time.Time) float64 {
	start := p.CreatedAt
	if start.IsZero() || start.Before(event.StartAt) {
		start = event.StartAt
	}

	end := now
	if end.IsZero() || end.After(event.EndAt) {
		end = event.EndAt
	}
	if event.ListeningCutoffAt != nil && end.After(*event.ListeningCutoffAt) {
		end = *event.ListeningCutoffAt
	}
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Hours()
}

// Activity refreshes use the same authoritative daily records and atomic
// contribution cursor as personal reports, never a personal-total delta.
func updateCultivationAudioHours(userID int64, _ float64) {
	if _, ok := syncCultivationFromDailyListeningStats(userID); !ok {
		log.Printf("活动刷新修为与宗门贡献结算失败: user=%d", userID)
	}
}
