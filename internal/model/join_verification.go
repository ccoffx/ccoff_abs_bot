package model

import "time"

// One durable current round per group/user, independent of listening accounts.
type JoinVerification struct {
	ID                  uint  `gorm:"primaryKey"`
	GroupID             int64 `gorm:"uniqueIndex:idx_join_verification_member"`
	UserID              int64 `gorm:"uniqueIndex:idx_join_verification_member"`
	ChannelID           int64
	Round               string
	Reason              string
	State               string `gorm:"index"`
	StartedAt           time.Time
	Deadline            time.Time `gorm:"index"`
	PrivateMessageID    int
	Confirmed           bool
	ConfirmedUpdateID   int
	RevokedThroughID    int
	RetryLeaveID        int
	RetryLeaveDate      int
	RetryLeaveUntil     time.Time
	OriginalPermissions string
	OriginalUntil       int64
	RestorePermissions  string
	RestoreUntil        int64
	Muted               bool
	LastError           string
	NotifiedAt          time.Time
	UpdatedAt           time.Time
}

// Persist before acknowledging Telegram updates; replay on restart.
type JoinVerificationEvent struct {
	UpdateID        int  `gorm:"primaryKey;autoIncrement:false"`
	Done            bool `gorm:"index"`
	Payload         string
	QuarantinedAt   *time.Time
	OriginalPayload *string
	CreatedAt       time.Time
}

// The group has one reusable entry for all active verification rounds.
type JoinVerificationPrompt struct {
	GroupID             int64 `gorm:"primaryKey"`
	MessageID           int
	PendingCount        int64
	MessageCreatedAt    time.Time
	IdleSince           time.Time
	LastEditedAt        time.Time
	LastRetireAttemptAt time.Time
	CloseByEdit         bool
	SendState           string
	SendAttemptedAt     time.Time
	RefreshRequested    bool
	UpdatedAt           time.Time
}

// Track message order separately so incoming messages cannot be overwritten by
// a concurrent save of the shared verification prompt.
type JoinVerificationGroupActivity struct {
	GroupID       int64 `gorm:"primaryKey"`
	LastMessageID int
}
