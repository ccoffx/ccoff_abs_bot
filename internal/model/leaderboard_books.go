package model

import "time"

type LeaderboardBookDay struct {
	DayKey          string `gorm:"primaryKey;not null"`
	AbsUserID       string `gorm:"primaryKey;not null"`
	AttemptedAt     time.Time
	CompletedAt     *time.Time
	InvalidSessions int
}

type LeaderboardBookDayEntry struct {
	DayKey      string `gorm:"primaryKey;not null"`
	AbsUserID   string `gorm:"primaryKey;not null"`
	Title       string `gorm:"primaryKey;not null"`
	ListenCount int
	TotalTime   float64
}
