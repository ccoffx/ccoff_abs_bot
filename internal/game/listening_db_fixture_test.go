package game

import (
	"testing"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func recordOfficialDailyListeningStats(userID int64, absID string, days map[string]float64, fetchedAt time.Time) (map[string]float64, error) {
	return recordOfficialDailyListeningStatsAt(userID, absID, days, fetchedAt, time.Now())
}

func recordOfficialDailyListeningStatsAt(userID int64, absID string, days map[string]float64, fetchedAt, now time.Time) (map[string]float64, error) {
	return recordListeningDays(userID, absID, days, fetchedAt, now, false)
}

func setupRetreatBackfillDB(t *testing.T) {
	t.Helper()
	setupListeningAbuseScheduleDB(t)
	if err := storage.DB.AutoMigrate(&model.Cultivation{}, &model.CultivationUpgradeEvent{}, &model.Sect{}, &model.SectMember{}, &model.SectContributionLog{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.User{TelegramID: 1, AbsUserID: "abs1", Role: "user", Status: "active"}).Error; err != nil {
		t.Fatal(err)
	}
}
