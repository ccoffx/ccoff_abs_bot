package textfmt

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf16"

	"github.com/rivo/uniseg"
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

func telegramNameHTMLWithLimit(userID int64, name string, maxUTF16 int) string {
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
		clusters := uniseg.NewGraphemes(name)
		length, end := 0, 0
		for clusters.Next() {
			length += len(utf16.Encode(clusters.Runes()))
			if length >= maxUTF16 {
				break
			}
			_, end = clusters.Positions()
		}
		name = name[:end] + "…"
	}
	escaped := html.EscapeString(name)
	if userID <= 0 {
		return escaped
	}
	return fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, userID, escaped)
}
