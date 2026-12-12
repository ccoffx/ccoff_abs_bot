package telegram

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func entityValue(text string, e tgbotapi.MessageEntity) string {
	units := utf16.Encode([]rune(text))
	return string(utf16.Decode(units[e.Offset : e.Offset+e.Length]))
}

func TestCopyablePreservesExactTextAndUTF16(t *testing.T) {
	values := []string{"秋日好运🎉", "卡密 a`b\\c_*[]", "积分 100 3\n续期 30 2"}
	var input strings.Builder
	for _, v := range values {
		input.WriteString("🎲 发送：" + textfmt.Copyable(v) + "\n")
	}
	text, entities := formatCopyable(input.String(), "")
	if len(entities) != len(values) {
		t.Fatalf("entities: %+v", entities)
	}
	for i, e := range entities {
		if got := entityValue(text, e); got != values[i] {
			t.Fatalf("copied %q, want %q", got, values[i])
		}
	}
	if entities[2].Type != "pre" || strings.ContainsAny(text, "\x02\x03") {
		t.Fatal("configuration must be a clean pre block")
	}
}

func TestCopyableTransportPreservesMessageOptions(t *testing.T) {
	msg := tgbotapi.NewMessage(-42, "发送："+textfmt.Copyable("参加抽奖 1"))
	msg.ReplyToMessageID = 12
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("返回", "home")))
	got := PrepareCopyable(msg).(tgbotapi.MessageConfig)
	if got.ReplyToMessageID != 12 || !reflect.DeepEqual(msg.ReplyMarkup, got.ReplyMarkup) || len(got.Entities) != 1 {
		t.Fatalf("message options lost: %+v", got)
	}
	edit := tgbotapi.NewEditMessageText(-42, 9, msg.Text)
	edited := PrepareCopyable(edit).(tgbotapi.EditMessageTextConfig)
	if edited.MessageID != 9 || edited.Text != got.Text || !reflect.DeepEqual(edited.Entities, got.Entities) {
		t.Fatalf("edit differs: %+v", edited)
	}
	again := PrepareCopyable(got).(tgbotapi.MessageConfig)
	if !reflect.DeepEqual(got, again) {
		t.Fatal("formatting is not idempotent")
	}
}

func TestCopyableRetainsMarkdownAndLegacyPlainCode(t *testing.T) {
	input := "**提示**：" + textfmt.Copyable("确认创建抽奖") + "，或 `取消`"
	got, entities := formatCopyable(input, "Markdown")
	if got != "**提示**：`确认创建抽奖`，或 `取消`" || len(entities) != 0 {
		t.Fatalf("Markdown: %q %+v", got, entities)
	}
	got, entities = formatCopyable("发送 `1` 或 `2`。", "")
	if got != "发送 1 或 2。" || len(entities) != 2 {
		t.Fatalf("plain code: %q %+v", got, entities)
	}
	got, entities = formatCopyable("说明含单个 ` 字符", "")
	if got != "说明含单个 ` 字符" || len(entities) != 0 {
		t.Fatalf("unmatched backtick changed: %q", got)
	}
}

func TestPlainTextDoesNotInterpretLiteralSecrets(t *testing.T) {
	value := "卡密：a`b\\c`d"
	got, entities := formatCopyable(value, "")
	if got != value || len(entities) != 0 {
		t.Fatalf("literal value changed: %q", got)
	}
}

func TestTelegramNameMentionPreservesLabelAndCopyableCommands(t *testing.T) {
	const name = "👩🏽‍💻 星[河]`<&"
	const id = 6293029585
	mention := textfmt.TelegramNameMention(id, name, textfmt.TelegramNameMaxUTF16)
	input := "🏆 " + mention + " 发送：" + textfmt.Copyable("确认 1")
	plain, entities := formatCopyable(input, "")
	if plain != "🏆 "+name+" 发送：确认 1" || len(entities) != 2 ||
		entities[0].Type != "text_mention" || entities[0].User == nil || entities[0].User.ID != id ||
		entityValue(plain, entities[0]) != name || entities[1].Type != "code" ||
		entityValue(plain, entities[1]) != "确认 1" {
		t.Fatalf("unexpected text or entities: %q %+v", plain, entities)
	}
	html, _ := formatCopyable(input, "HTML")
	if html != "🏆 "+textfmt.TelegramNameHTML(id, name)+" 发送：<code>确认 1</code>" {
		t.Fatalf("unexpected HTML: %q", html)
	}
	noID, entities := formatCopyable(textfmt.TelegramNameMention(0, name, textfmt.TelegramNameMaxUTF16), "")
	if noID != name || len(entities) != 0 {
		t.Fatalf("unexpected mention for an unknown ID: %q %+v", noID, entities)
	}
}

func TestLegacyMarkdownReplyLinksTheEntireBracketNickname(t *testing.T) {
	for _, name := range []string{"]", "👩🏽‍💻 星[河]`<&"} {
		mention := textfmt.TelegramNameMention(42, name, textfmt.TelegramNameMaxUTF16)
		input := "**标题\\_测试** · _说明_ · [入口](https://example.com/)\n" +
			"道友：" + mention + "\n原样：\\[款项] <&\n命令：`查看` 或 " + textfmt.Copyable("确认 `1`")
		msg := tgbotapi.NewMessage(1, input)
		msg.ParseMode = tgbotapi.ModeMarkdown
		edit := tgbotapi.NewEditMessageText(1, 2, input)
		edit.ParseMode = tgbotapi.ModeMarkdown
		want := `<b>标题_测试</b> · <i>说明</i> · <a href="https://example.com/">入口</a>` +
			"\n道友：" + textfmt.TelegramNameHTML(42, name) +
			"\n原样：[款项] &lt;&amp;\n命令：<code>查看</code> 或 <code>确认 `1`</code>"
		sent := PrepareCopyable(msg).(tgbotapi.MessageConfig)
		edited := PrepareCopyable(edit).(tgbotapi.EditMessageTextConfig)
		if sent.ParseMode != tgbotapi.ModeHTML || sent.Text != want ||
			edited.ParseMode != tgbotapi.ModeHTML || edited.Text != want {
			t.Fatalf("nickname or message formatting changed: send=%q edit=%q", sent.Text, edited.Text)
		}
	}
}

func TestLiteralTextCannotCreateOrInterruptNameMentions(t *testing.T) {
	const literal = "📚 书名\x0442:书名\x05\n另一段\x04普通正文\n"
	html, _ := formatCopyable(literal, tgbotapi.ModeHTML)
	if html != literal {
		t.Fatalf("literal metadata became formatting: %q", html)
	}
	mention := textfmt.TelegramNameMention(42, "玩家", textfmt.TelegramNameMaxUTF16)
	input := literal + "道友：" + mention + "\n后续正文"
	got, entities := formatCopyable(input, "")
	if got != literal+"道友：玩家\n后续正文" || len(entities) != 1 ||
		entities[0].User == nil || entities[0].User.ID != 42 || entityValue(got, entities[0]) != "玩家" {
		t.Fatalf("literal text affected the legitimate mention: %q %+v", got, entities)
	}
	altered := strings.Replace(mention, "玩家", "另一位", 1)
	if got, entities := formatCopyable(altered, ""); got != altered || len(entities) != 0 {
		t.Fatalf("altered marker became a mention: %q %+v", got, entities)
	}
}
