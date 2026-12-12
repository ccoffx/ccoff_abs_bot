package textfmt

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// A process-local key lets the transport distinguish generated mentions from
// literal text such as imported book titles. Persist names as plain text or
// rebuild mentions from saved user IDs when sending a durable notification.
var telegramNameKey = []byte(rand.Text())

// TelegramNameMention marks a name for the current process's Telegram transport.
func TelegramNameMention(userID int64, name string, maxUTF16 int) string {
	name = TelegramNameText(name, maxUTF16)
	if name == "" {
		return ""
	}
	payload := fmt.Sprintf("%d:%s", userID, name)
	return "\x04" + telegramMentionSignature(payload) + ":" + payload + "\x05"
}

type TelegramMention struct {
	Start, End int
	UserID     int64
	Name       string
}

// NextTelegramMention reports the first authenticated span, with byte offsets
// into text. Malformed spans are left in the surrounding literal text.
func NextTelegramMention(text string) (TelegramMention, bool) {
	for offset := 0; offset < len(text); {
		open := strings.IndexByte(text[offset:], '\x04')
		if open < 0 {
			break
		}
		start := offset + open
		offset = start + 1
		end := strings.IndexAny(text[offset:], "\x04\x05")
		if end < 0 {
			break
		}
		end += offset
		if text[end] != '\x05' {
			offset = end
			continue
		}
		signature, payload, ok := strings.Cut(text[offset:end], ":")
		offset = end + 1
		if !ok || !hmac.Equal([]byte(signature), []byte(telegramMentionSignature(payload))) {
			continue
		}
		id, name, ok := strings.Cut(payload, ":")
		userID, err := strconv.ParseInt(id, 10, 64)
		if ok && err == nil && name != "" {
			return TelegramMention{Start: start, End: offset, UserID: userID, Name: name}, true
		}
	}
	return TelegramMention{}, false
}

func PlainTelegramNameMentions(text string) string {
	mention, ok := NextTelegramMention(text)
	if !ok {
		return text
	}
	var plain strings.Builder
	for ok {
		plain.WriteString(text[:mention.Start])
		plain.WriteString(mention.Name)
		text = text[mention.End:]
		mention, ok = NextTelegramMention(text)
	}
	plain.WriteString(text)
	return plain.String()
}

func telegramMentionSignature(payload string) string {
	mac := hmac.New(sha256.New, telegramNameKey)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}
