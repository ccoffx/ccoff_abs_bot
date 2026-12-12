package activity

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf16"

	"ccoff-abs-bot/internal/announcements"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

var lotteryNameAnchor = regexp.MustCompile(`<a href="tg://user\?id=[0-9]+">|</a>`)

func lotteryTextUnits(text string) int {
	units := 0
	for _, r := range text {
		units += utf16.RuneLen(r)
	}
	return units
}

// Public announcements keep one tracked message and its action button. Full
// prize lists are sent in private previews; winners can query their own prize.
func lotterySummaryBody(header string, lines []string, footer string, linkedHTML bool) announcements.MessageBody {
	const maxUnits, maxEntities = 3800, 100

	omitted := func(count int) string {
		if count <= 0 {
			return ""
		}
		return fmt.Sprintf("…其余 %d 项未在公告中展示。\n", count)
	}
	render := func(text string) (body announcements.MessageBody, units, entities int) {
		if linkedHTML {
			visible := html.UnescapeString(lotteryNameAnchor.ReplaceAllString(text, ""))
			return announcements.MessageBody{Text: text}, lotteryTextUnits(visible), strings.Count(text, `<a href="tg://user?id=`)
		}
		body.Text, body.Entities = telegram.RenderPlainText(text, true)
		return body, lotteryTextUnits(body.Text), len(body.Entities)
	}

	var summary announcements.MessageBody
	if !linkedHTML {
		summary.Entities = []tgbotapi.MessageEntity{}
	}
	var text strings.Builder
	usedUnits, usedEntities := 0, 0
	appendBody := func(body announcements.MessageBody, units, entities int) {
		text.WriteString(body.Text)
		for _, entity := range body.Entities {
			entity.Offset += usedUnits
			summary.Entities = append(summary.Entities, entity)
		}
		usedUnits += units
		usedEntities += entities
	}

	appendBody(render(header))
	footerBody, footerUnits, footerEntities := render(footer)
	for i, line := range lines {
		// Each row is an independent field. Send the prepared entities so a
		// backtick in one prize name cannot pair with one in a later row.
		body, units, entities := render(line)
		if usedUnits+units+footerUnits+lotteryTextUnits(omitted(len(lines)-i-1)) > maxUnits ||
			usedEntities+entities+footerEntities > maxEntities {
			note := omitted(len(lines) - i)
			appendBody(announcements.MessageBody{Text: note}, lotteryTextUnits(note), 0)
			break
		}
		appendBody(body, units, entities)
	}
	appendBody(footerBody, footerUnits, footerEntities)
	summary.Text = text.String()
	return summary
}
