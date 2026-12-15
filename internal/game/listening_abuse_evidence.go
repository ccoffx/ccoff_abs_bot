package game

import (
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

type abuseEvidence struct {
	processed, pending bool
	stats              []model.DailyListeningStat
}

// Keep reports tied to the current ABS binding, and never combine days across rebinds.
func loadAbuseEvidence(db *gorm.DB, users []model.User, day, previous string) (map[int64]*abuseEvidence, error) {
	ids := make([]int64, 0, len(users))
	bindings := make(map[int64]string, len(users))
	result := make(map[int64]*abuseEvidence, len(users))
	for _, u := range users {
		ids = append(ids, u.TelegramID)
		bindings[u.TelegramID] = u.AbsUserID
		result[u.TelegramID] = &abuseEvidence{}
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		var done []int64
		if err := tx.Model(&model.ListeningAbuseRecord{}).Where("user_id IN ? AND day_key=? AND action IN ?", ids, day, []string{storage.ListeningAbuseActionWarning, storage.ListeningAbuseActionFreeze}).Pluck("user_id", &done).Error; err != nil {
			return err
		}
		for _, id := range done {
			result[id].processed = true
		}
		days := []string{day, previous}
		var waiting []model.ListeningDayClose
		if err := tx.Select("user_id", "abs_user_id").Where("user_id IN ? AND day_key IN ? AND status=?", ids, days, "pending").Find(&waiting).Error; err != nil {
			return err
		}
		for _, w := range waiting {
			if w.AbsUserID == bindings[w.UserID] {
				result[w.UserID].pending = true
			}
		}
		var stats []model.DailyListeningStat
		if err := tx.Select("user_id", "abs_user_id", "day_key", "raw_seconds", "last_fetched_at", "archived", "official_policy").Where("user_id IN ? AND day_key IN ?", ids, days).Find(&stats).Error; err != nil {
			return err
		}
		for _, stat := range stats {
			if stat.AbsUserID == bindings[stat.UserID] {
				e := result[stat.UserID]
				e.stats = append(e.stats, stat)
			}
		}
		return nil
	})
	return result, err
}
