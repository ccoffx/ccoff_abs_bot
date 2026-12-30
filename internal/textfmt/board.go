package textfmt

import (
	"fmt"
	"strings"

	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/rivo/uniseg"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

var boardNumbers = message.NewPrinter(language.SimplifiedChinese)

func Number[T ~int | ~int64](n T) string { return boardNumbers.Sprintf("%d", n) }

func RankPrefix(rank int) string {
	if rank >= 1 && rank <= 3 {
		return [...]string{"🥇 ", "🥈 ", "🥉 "}[rank-1]
	}
	return fmt.Sprintf("<b>%d.</b> ", rank)
}

// SectLabel returns plain text. Escape it for the message's parse mode.
func SectLabel(name string, owner bool) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "【散修】"
	}
	label := "【" + name + "】"
	if owner {
		label += " 👑宗主"
	}
	return label
}

// Reserve space for the full sect label on narrow screens. Keep at least
// six wide characters of the nickname even when the sect name is long.
func BoardName(name, suffix string) string {
	name = TelegramNameText(name, 96)
	limit := max(12, 30-uniseg.StringWidth(suffix))
	if uniseg.StringWidth(name) <= limit {
		return name
	}
	clusters := graphemes.FromString(name)
	end, width := 0, 0
	for clusters.Next() {
		width += uniseg.StringWidth(clusters.Value())
		if width > limit {
			break
		}
		end = clusters.End()
	}
	return name[:end] + "…"
}
