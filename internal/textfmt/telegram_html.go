package textfmt

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf16"

	"github.com/clipperhouse/uax29/v2/graphemes"
)

const TelegramNameMaxUTF16 = 192

type TelegramNameRow struct {
	Prefix string
	UserID int64
	Name   string
	Suffix string
}

func FormatTelegramNamePageHTML(header, footer string, rows []TelegramNameRow) string {
	if len(rows) == 0 {
		return header + footer
	}
	const messageLimit = 4096
	remaining := messageLimit - len(utf16.Encode([]rune(header+footer)))
	for _, row := range rows {
		remaining -= len(utf16.Encode([]rune(row.Prefix + row.Suffix)))
	}
	nameLimit := remaining / len(rows)
	var text strings.Builder
	text.WriteString(header)
	for _, row := range rows {
		text.WriteString(row.Prefix)
		text.WriteString(telegramNameHTMLWithLimit(row.UserID, row.Name, nameLimit))
		text.WriteString(row.Suffix)
	}
	text.WriteString(footer)
	return text.String()
}

func TelegramNameHTML(userID int64, name string) string {
	return telegramNameHTMLWithLimit(userID, name, TelegramNameMaxUTF16)
}

// TelegramNameCopyable protects the name from legacy command formatting in plain messages.
func TelegramNameCopyable(name string, maxUTF16 int) string {
	return Copyable(TelegramNameText(name, maxUTF16))
}

func telegramNameHTMLWithLimit(userID int64, name string, maxUTF16 int) string {
	escaped := html.EscapeString(TelegramNameText(name, maxUTF16))
	if userID <= 0 || escaped == "" {
		return escaped
	}
	return fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, userID, escaped)
}

// TelegramNameText preserves the name's internal spacing and truncates at a grapheme boundary.
func TelegramNameText(name string, maxUTF16 int) string {
	maxUTF16 = min(maxUTF16, TelegramNameMaxUTF16)
	if maxUTF16 <= 0 {
		return ""
	}
	name = strings.TrimSpace(strings.Map(func(char rune) rune {
		if char < 0x20 || char == 0x7f || char == '\u2028' || char == '\u2029' {
			return ' '
		}
		return char
	}, name))
	if name == "" {
		name = "道友"
	}
	if len(utf16.Encode([]rune(name))) > maxUTF16 {
		clusters := graphemes.FromString(name)
		length, end := 0, 0
		for clusters.Next() {
			for _, char := range clusters.Value() {
				length += utf16.RuneLen(char)
			}
			if length >= maxUTF16 {
				break
			}
			end = clusters.End()
		}
		name = name[:end] + "…"
	}
	return name
}
