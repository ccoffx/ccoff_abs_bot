package storage

import (
	"fmt"
	"strconv"

	"gorm.io/gorm"
)

// Telegram message IDs are local to one chat. Never use the unscoped
// compatibility value as authority to unpin a message after a migration.
func PinKey(key string, chatID int64) string {
	return key + ":" + strconv.FormatInt(chatID, 10)
}

func PinnedMessageID(key string, chatID int64) (int, error) {
	if DB == nil || chatID == 0 {
		return 0, fmt.Errorf("invalid pin storage or chat")
	}
	id, err := GetConfigIntChecked(PinKey(key, chatID), 0)
	if err != nil {
		return 0, err
	}
	if id < 0 {
		return 0, fmt.Errorf("invalid pinned message id: %d", id)
	}
	if id == 0 {
		// Preserve the existing error signal for corrupted legacy settings.
		if _, err := GetConfigIntChecked(key, 0); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func SavePinnedMessageID(key string, chatID int64, messageID int) error {
	if DB == nil || chatID == 0 || messageID <= 0 {
		return fmt.Errorf("invalid pin receipt")
	}
	value := strconv.Itoa(messageID)
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := UpsertSystemConfigValueInTx(tx, PinKey(key, chatID), value); err != nil {
			return err
		}
		return UpsertSystemConfigValueInTx(tx, key, value)
	})
}
