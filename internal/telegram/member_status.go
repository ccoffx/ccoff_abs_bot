package telegram

import tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

// ValidMemberChange checks the Bot API status values before interpreting a
// transition. Older inbox records may omit the previous member entirely.
func ValidMemberChange(e *tgbotapi.ChatMemberUpdated) bool {
	if e == nil || e.Chat.ID == 0 || e.NewChatMember.User == nil || e.NewChatMember.User.ID <= 0 || !KnownMemberStatus(e.NewChatMember.Status) {
		return false
	}
	old := e.OldChatMember
	if old.User != nil && old.User.ID != e.NewChatMember.User.ID {
		return false
	}
	return (old.Status == "" && old.User == nil) || KnownMemberStatus(old.Status)
}

// KnownMemberStatus validates both live lookups and queued updates.
func KnownMemberStatus(status string) bool {
	switch status {
	case "creator", "administrator", "member", "restricted", "left", "kicked":
		return true
	}
	return false
}
