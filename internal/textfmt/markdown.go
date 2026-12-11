package textfmt

import (
	"fmt"
	"strings"
)

func TelegramIdentityLink(userID int64) string {
	if userID <= 0 {
		return ""
	}
	return fmt.Sprintf(" [身份](tg://user?id=%d)", userID)
}

func EscapeMarkdown(text string) string {
	text = strings.ReplaceAll(text, "_", "\\_")
	text = strings.ReplaceAll(text, "*", "\\*")
	text = strings.ReplaceAll(text, "[", "\\[")
	text = strings.ReplaceAll(text, "`", "\\`")
	return text
}

func UnescapeMarkdown(text string) string {
	return strings.NewReplacer(`\_`, `_`, `\*`, `*`, `\[`, `[`, "\\`", "`").Replace(text)
}

func EscapeMarkdownPreservingEscapes(text string) string {
	var b strings.Builder
	prevBackslash := false
	for _, r := range text {
		if (r == '_' || r == '*' || r == '[' || r == '`') && !prevBackslash {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
		prevBackslash = r == '\\'
	}
	return b.String()
}

func InventoryItemMarkdownName(name string) string {
	name = strings.Map(func(r rune) rune {
		if ContainsDisallowedControl(string(r), false) {
			return ' '
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = "-"
	}
	return EscapeMarkdown(name)
}

func TruncateRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "..."
}
