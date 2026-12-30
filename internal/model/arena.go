package model

import "time"

// ActiveChat and DuelSeat are nullable reservations. Closing a game releases
// them without deleting the original players or their settlement records.
type ArenaRound struct {
	ID         uint
	CreatedAt  time.Time
	ChatID     int64
	MessageID  int
	Kind       string
	Cost       int
	Status     string    `gorm:"index:idx_arena_due,priority:1"`
	ExpiresAt  time.Time `gorm:"index:idx_arena_due,priority:2"`
	ActiveChat *int64    `gorm:"uniqueIndex"`
	Stage      int
	Reason     string
	PoolPoints int
	PanelDirty bool `gorm:"index"`
	Revision   int
	Page       int
}

type ArenaEntry struct {
	ID        uint
	RoundID   uint  `gorm:"uniqueIndex:idx_arena_player,priority:1"`
	UserID    int64 `gorm:"uniqueIndex:idx_arena_player,priority:2"`
	UserName  string
	DuelSeat  *int64 `gorm:"uniqueIndex"`
	First     int
	Second    int
	Confirmed bool
	Auto      bool
	Score     int
	Place     int
	Reward    int
}
