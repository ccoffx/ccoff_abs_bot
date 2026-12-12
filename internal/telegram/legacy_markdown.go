package telegram

import (
	"html"
	"strings"

	"ccoff-abs-bot/internal/textfmt"
)

// legacyMarkdownHTML translates the formatting used in reply templates when a
// nickname needs HTML. Keep generated spans opaque until formatCopyable runs.
func legacyMarkdownHTML(text string) string {
	var out strings.Builder
	for len(text) > 0 {
		start := strings.IndexAny(text, "\\`*_[\x02\x04")
		if start < 0 {
			out.WriteString(html.EscapeString(text))
			break
		}
		out.WriteString(html.EscapeString(text[:start]))
		text = text[start:]

		switch text[0] {
		case '\x02':
			if end := strings.IndexByte(text[1:], '\x03'); end >= 0 {
				out.WriteString(text[:end+2])
				text = text[end+2:]
				continue
			}
		case '\x04':
			if mention, ok := textfmt.NextTelegramMention(text); ok && mention.Start == 0 {
				out.WriteString(text[:mention.End])
				text = text[mention.End:]
				continue
			}
		case '\\':
			if len(text) > 1 && strings.ContainsRune("_*`[", rune(text[1])) {
				out.WriteByte(text[1])
				text = text[2:]
				continue
			}
		case '`', '*', '_':
			if rendered, rest, ok := legacyMarkdownSpan(text); ok {
				out.WriteString(rendered)
				text = rest
				continue
			}
		case '[':
			if label, rest, ok := strings.Cut(text[1:], "]("); ok {
				if link, tail, ok := strings.Cut(rest, ")"); ok && link != "" && !strings.ContainsAny(label, "]\n\x02\x04") {
					out.WriteString(`<a href="` + html.EscapeString(link) + `">` + html.EscapeString(label) + "</a>")
					text = tail
					continue
				}
			}
		}
		out.WriteByte(text[0])
		text = text[1:]
	}
	return out.String()
}

func legacyMarkdownSpan(text string) (rendered, rest string, ok bool) {
	delimiter, tag := text[:1], "i"
	switch text[0] {
	case '`':
		tag = "code"
		if strings.HasPrefix(text, "```") {
			delimiter, tag = "```", "pre"
		}
	case '*':
		tag = "b"
		if strings.HasPrefix(text, "**") {
			delimiter = "**"
		}
	}
	body, rest, ok := strings.Cut(text[len(delimiter):], delimiter)
	if !ok || strings.ContainsAny(body, "\x02\x04") {
		return "", "", false
	}
	switch tag {
	case "pre":
		body = strings.TrimPrefix(body, "\n")
	case "b", "i":
		body = textfmt.UnescapeMarkdown(body)
	}
	return "<" + tag + ">" + html.EscapeString(body) + "</" + tag + ">", rest, true
}
