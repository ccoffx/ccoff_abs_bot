package spiritfire

import (
	"slices"
	"time"

	"ccoff-abs-bot/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type MasteryPlan struct {
	IDs             []uint
	Points, Scrolls int
}

// Listed flames still belong to their seller and count towards the price.
func currentMasteries(tx *gorm.DB, user int64) *gorm.DB {
	return tx.Model(&model.SpiritFireMastery{}).
		Joins("JOIN spirit_fires f ON f.id = spirit_fire_masteries.fire_id AND f.owner_id = spirit_fire_masteries.user_id").
		Where("spirit_fire_masteries.user_id = ? AND f.rank > 1", user)
}

func MasteryCount(tx *gorm.DB, user int64) (int64, error) {
	var n int64
	err := currentMasteries(tx, user).Count(&n).Error
	return n, err
}

func MasteryPlanFor(tx *gorm.DB, user int64) (MasteryPlan, error) {
	var p MasteryPlan
	if err := currentMasteries(tx, user).Pluck("fire_id", &p.IDs).Error; err != nil {
		return p, err
	}
	if n := len(p.IDs); n > 0 {
		p.Points, p.Scrolls = 1500*n, n
		return p, nil
	}
	var history int64
	if err := tx.Model(&model.SpiritFireMasteryHistory{}).Where("user_id = ?", user).Count(&history).Error; err != nil {
		return p, err
	}
	if history > 0 {
		p.Points = 500
	}
	return p, nil
}

func grantMastery(tx *gorm.DB, user int64, fire uint, now time.Time) error {
	if err := tx.Create(&model.SpiritFireMastery{UserID: user, FireID: fire, CreatedAt: now}).Error; err != nil {
		return err
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.SpiritFireMasteryHistory{UserID: user, FireID: fire, CreatedAt: now}).Error
}

func endOwnership(tx *gorm.DB, f model.SpiritFire, now time.Time) error {
	if err := RemoveFromLoadout(tx, f.OwnerID, f.ID, now); err != nil {
		return err
	}
	return tx.Where("user_id = ? AND fire_id = ?", f.OwnerID, f.ID).Delete(&model.SpiritFireMastery{}).Error
}

// Copy instead of moving so neither Telegram identity can claim another free mastery.
func CopyMasteryHistory(tx *gorm.DB, oldID, newID int64) error {
	return tx.Exec(`INSERT INTO spirit_fire_mastery_histories (user_id, fire_id, created_at)
        SELECT ?, fire_id, created_at FROM spirit_fire_mastery_histories WHERE user_id = ?
        ON CONFLICT(user_id, fire_id) DO NOTHING`, newID, oldID).Error
}

// Called inside Initialize's transaction. Only the first upgrade may grant
// legacy loadouts, so later reacquisitions cannot revive an expired mastery.
func migrateMastery(tx *gorm.DB, now time.Time) error {
	var state model.SpiritFireState
	if err := tx.First(&state, 1).Error; err != nil || state.MasteryUpgradeDay != "" {
		return err
	}
	if err := tx.Exec(`INSERT INTO spirit_fire_mastery_histories (user_id,fire_id,created_at)
        SELECT user_id,fire_id,created_at FROM spirit_fire_masteries WHERE true
        ON CONFLICT(user_id,fire_id) DO NOTHING`).Error; err != nil {
		return err
	}
	if err := tx.Where(`NOT EXISTS (SELECT 1 FROM spirit_fires f WHERE f.id = spirit_fire_masteries.fire_id
        AND f.owner_id = spirit_fire_masteries.user_id AND f.rank > 1 AND f.owner_id <> 0)`).Delete(&model.SpiritFireMastery{}).Error; err != nil {
		return err
	}

	var fires []model.SpiritFire
	if err := tx.Where(`owner_id <> 0 AND rank > 1 AND NOT EXISTS
        (SELECT 1 FROM spirit_fire_masteries m WHERE m.fire_id = spirit_fires.id AND m.user_id = spirit_fires.owner_id)`).Find(&fires).Error; err != nil {
		return err
	}
	for _, f := range fires {
		next, err := LoadoutAt(tx, f.OwnerID, Tomorrow(now))
		if err != nil {
			return err
		}
		today, _, err := PreviewDay(tx, f.OwnerID, Day(now))
		if err != nil {
			return err
		}
		// An acquisition today cannot have been the source of today's snapshot.
		active := Day(f.AcquiredAt) < Day(now) && slices.Contains(today, f.ID)
		scheduled := f.ListingID == 0 && slices.Contains(next, f.ID)
		if active || scheduled {
			if err := grantMastery(tx, f.OwnerID, f.ID, now); err != nil {
				return err
			}
		}
	}
	if err := tx.Where("done = ? AND action IN ?", false, []string{"learn", "cashout", "release", "market_list"}).Delete(&model.SpiritFireQuote{}).Error; err != nil {
		return err
	}
	return tx.Model(&state).Update("mastery_upgrade_day", Day(now)).Error
}
