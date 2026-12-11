package textfmt

import "testing"

func TestTelegramNameHTML(t *testing.T) {
	for _, test := range []struct {
		id   int64
		name string
		want string
	}{
		{42, "EL_Elysion", `<a href="tg://user?id=42">EL_Elysion</a>`},
		{42, "旅人<&>🪐", `<a href="tg://user?id=42">旅人&lt;&amp;&gt;🪐</a>`},
		{42, "旅人  🪐", `<a href="tg://user?id=42">旅人  🪐</a>`},
		{0, "旅人<&>", "旅人&lt;&amp;&gt;"},
		{42, " ", `<a href="tg://user?id=42">道友</a>`},
	} {
		if got := TelegramNameHTML(test.id, test.name); got != test.want {
			t.Errorf("TelegramNameHTML(%d, %q) = %q, want %q", test.id, test.name, got, test.want)
		}
	}
}

func TestTelegramNameTextTruncatesWholeGraphemes(t *testing.T) {
	if got := TelegramNameText("旅人  👩🏽‍💻周游", 9); got != "旅人  …" {
		t.Fatalf("truncation cut an emoji sequence or lost internal spaces: %q", got)
	}
	if got := TelegramNameText("क्षक्ष", 3); got != "…" {
		t.Fatalf("truncation cut a Devanagari conjunct: %q", got)
	}
}
