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
		{0, "旅人<&>", "旅人&lt;&amp;&gt;"},
		{42, " ", `<a href="tg://user?id=42">道友</a>`},
	} {
		if got := TelegramNameHTML(test.id, test.name); got != test.want {
			t.Errorf("TelegramNameHTML(%d, %q) = %q, want %q", test.id, test.name, got, test.want)
		}
	}
}
