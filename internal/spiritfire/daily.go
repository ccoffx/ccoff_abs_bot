package spiritfire

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"ccoff-abs-bot/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const FusionEfficiencyPercent = 80

// DailyBonus applies the rule in effect for the cultivation day to ordinary
// cultivation. Retreat and sect owner bonuses are settled independently.
func DailyBonus(stat model.DailyListeningStat, percent float64, balanceDay string) float64 {
	if balanceDay != "" && stat.DayKey >= balanceDay {
		return stat.CultivationBonusHours(percent)
	}

	base := stat.EffectiveHours
	if math.IsNaN(base) || math.IsInf(base, 0) || base < 0 || percent < 0 {
		return 0
	}

	creditedSeconds := stat.BonusListeningSeconds()
	if math.IsNaN(creditedSeconds) || math.IsInf(creditedSeconds, 0) || creditedSeconds < 0 {
		return 0
	}
	creditedHours := math.Min(24, creditedSeconds/3600)
	return math.Max(0, creditedHours-base) * percent / 100
}

// Snapshot resolves historical loadout revisions, not current ownership. A
// transfer cannot rewrite yesterday, and late ABS corrections use the same rate.
func Snapshot(tx *gorm.DB, user int64, day string) (model.SpiritFireDaily, error) {
	var state model.SpiritFireState
	if err := tx.First(&state, 1).Error; err != nil {
		return model.SpiritFireDaily{}, err
	}
	return snapshot(tx, user, day, state)
}

func snapshot(tx *gorm.DB, user int64, day string, state model.SpiritFireState) (model.SpiritFireDaily, error) {
	s := model.SpiritFireDaily{UserID: user, DayKey: day, FireIDs: "[]", FusionEfficiencyPercent: 100}
	if day < state.LaunchDay {
		return s, nil
	}
	err := tx.Where("user_id = ? AND day_key = ?", user, day).First(&s).Error
	if err == nil {
		return s, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return s, err
	}
	ids, err := LoadoutAt(tx, user, day)
	if err != nil {
		return s, err
	}
	rules, err := RulesAt(tx, day)
	if err != nil {
		return s, err
	}
	s.FireIDs = Encode(ids)
	if err := setSnapshotRate(tx, &s, ids, rules, state.BonusBalanceDay); err != nil {
		return s, err
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&s).Error; err != nil {
		return s, err
	}
	err = tx.Where("user_id = ? AND day_key = ?", user, day).First(&s).Error
	return s, err
}

// PreviewDay reads the settled rate when available without freezing a new day.
func PreviewDay(tx *gorm.DB, user int64, day string) ([]uint, float64, error) {
	var s model.SpiritFireDaily
	err := tx.Where("user_id = ? AND day_key = ?", user, day).Take(&s).Error
	if err == nil {
		var ids []uint
		err = json.Unmarshal([]byte(s.FireIDs), &ids)
		return ids, s.EffectivePercent(), err
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, 0, err
	}
	ids, err := LoadoutAt(tx, user, day)
	if err != nil {
		return nil, 0, err
	}
	rate, err := PreviewRate(tx, ids, day)
	return ids, rate, err
}

// PreviewRate applies scheduled rules to a saved or draft loadout.
func PreviewRate(tx *gorm.DB, ids []uint, day string) (float64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var state model.SpiritFireState
	if err := tx.First(&state, 1).Error; err != nil {
		return 0, err
	}
	rules, err := RulesAt(tx, day)
	if err != nil {
		return 0, err
	}
	s := model.SpiritFireDaily{DayKey: day}
	if err := setSnapshotRate(tx, &s, ids, rules, state.BonusBalanceDay); err != nil {
		return 0, err
	}
	return s.EffectivePercent(), nil
}

func setSnapshotRate(tx *gorm.DB, s *model.SpiritFireDaily, ids []uint, rules Rules, balanceDay string) error {
	s.Percent = 0
	s.FusionEfficiencyPercent = 100
	if len(ids) > 1 && balanceDay != "" && s.DayKey >= balanceDay {
		s.FusionEfficiencyPercent = FusionEfficiencyPercent
	}
	if len(ids) == 0 {
		return nil
	}
	// A single query also detects duplicate or missing IDs via cardinality.
	var grades []int
	if err := tx.Model(&model.SpiritFire{}).Where("id IN ? AND id > 1", ids).Pluck("grade", &grades).Error; err != nil {
		return err
	}
	if len(grades) != len(ids) {
		return fmt.Errorf("异火搭配快照异常")
	}
	for _, grade := range grades {
		s.Percent += rules.Percents[grade]
	}
	return nil
}

func repriceBonusBalance(tx *gorm.DB, state model.SpiritFireState) error {
	var snapshots []model.SpiritFireDaily
	if err := tx.Where("day_key >= ? AND day_key >= ?", state.BonusBalanceDay, state.LaunchDay).Find(&snapshots).Error; err != nil {
		return err
	}
	for _, snap := range snapshots {
		var ids []uint
		if err := json.Unmarshal([]byte(snap.FireIDs), &ids); err != nil {
			return fmt.Errorf("read fire snapshot %d: %w", snap.ID, err)
		}
		if len(ids) == 0 && snap.Percent == 0 {
			continue
		}
		rules, err := RulesAt(tx, snap.DayKey)
		if err != nil {
			return err
		}
		if err := setSnapshotRate(tx, &snap, ids, rules, state.BonusBalanceDay); err != nil {
			return err
		}
		if err := tx.Model(&snap).UpdateColumns(map[string]any{
			"percent": snap.Percent, "fusion_efficiency_percent": snap.FusionEfficiencyPercent,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

// RefreshDaily stores components independently. EffectiveHours retains its
// existing meaning (ordinary suppressed hours) for sect activity calculations.
func RefreshDaily(tx *gorm.DB, stat *model.DailyListeningStat, base float64, now time.Time) error {
	if stat.DayKey > Day(now) {
		return nil
	}
	var state model.SpiritFireState
	if err := tx.First(&state, 1).Error; err != nil {
		return err
	}
	snap, err := snapshot(tx, stat.UserID, stat.DayKey, state)
	if err != nil {
		return err
	}
	return refreshDailyWithPercent(tx, stat, base, snap.EffectivePercent(), state.BonusBalanceDay)
}

// RefreshDailyBatch reuses immutable daily snapshots in a single user's locked
// transaction. Only previously unseen dates need to resolve historical loadouts.
func RefreshDailyBatch(tx *gorm.DB, stats []model.DailyListeningStat, bases map[string]float64, now time.Time) error {
	if len(stats) == 0 {
		return nil
	}
	user := stats[0].UserID
	var state model.SpiritFireState
	if err := tx.First(&state, 1).Error; err != nil {
		return err
	}
	var snapshots []model.SpiritFireDaily
	days := make([]string, 0, len(stats))
	for _, stat := range stats {
		days = append(days, stat.DayKey)
	}
	if err := tx.Where("user_id = ? AND day_key IN ?", user, days).Find(&snapshots).Error; err != nil {
		return err
	}
	byDay := make(map[string]model.SpiritFireDaily, len(snapshots))
	for _, snap := range snapshots {
		byDay[snap.DayKey] = snap
	}
	today := Day(now)
	for i := range stats {
		stat := &stats[i]
		if stat.UserID != user {
			return fmt.Errorf("SPIRIT_FIRE_BATCH_USER_MISMATCH")
		}
		if stat.DayKey > today {
			continue
		}
		percent := 0.0
		if stat.DayKey >= state.LaunchDay {
			snap, ok := byDay[stat.DayKey]
			if !ok {
				var err error
				snap, err = snapshot(tx, user, stat.DayKey, state)
				if err != nil {
					return err
				}
				byDay[stat.DayKey] = snap
			}
			percent = snap.EffectivePercent()
		}
		if err := refreshDailyWithPercent(tx, stat, bases[stat.DayKey], percent, state.BonusBalanceDay); err != nil {
			return err
		}
	}
	return nil
}

func refreshDailyWithPercent(tx *gorm.DB, stat *model.DailyListeningStat, base float64, percent float64, balanceDay string) error {
	oldBase, oldBonus := stat.BaseCultivationHours, stat.SpiritFireHours
	stat.BaseCultivationHours = base
	stat.SpiritFireHours = DailyBonus(*stat, percent, balanceDay)
	if stat.ID == 0 || (oldBase == base && oldBonus == stat.SpiritFireHours) {
		return nil
	}
	return tx.Model(&model.DailyListeningStat{}).Where("id = ?", stat.ID).Updates(map[string]any{"base_cultivation_hours": base, "spirit_fire_hours": stat.SpiritFireHours}).Error
}
