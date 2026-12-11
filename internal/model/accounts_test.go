package model

import "testing"

func TestUserDisplayLabel(t *testing.T) {
	for _, tc := range []struct {
		name string
		user User
		want string
	}{
		{"cached name", User{TelegramID: 12, Username: "ghost_tg_12", DisplayName: " 真人 "}, "真人"},
		{"cached name preferred", User{TelegramID: 12, Username: "abs_account", DisplayName: "Telegram昵称"}, "Telegram昵称"},
		{"normal account", User{TelegramID: 12, Username: " abs_account "}, "abs_account"},
		{"missing cached name", User{TelegramID: 12, Username: "ghost_tg_12"}, "道友12"},
		{"cached placeholder", User{TelegramID: 12, Username: "account", DisplayName: "ghost_tg_12"}, "account"},
		{"Telegram handle with wallet prefix", User{TelegramID: 12, DisplayName: "@ghost_tg_fan"}, "@ghost_tg_fan"},
		{"Telegram handle matching wallet login", User{TelegramID: 12, DisplayName: "@ghost_tg_12"}, "@ghost_tg_12"},
		{"empty names", User{TelegramID: 12}, "道友12"},
		{"unknown identity", User{}, "未知用户"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.user.DisplayLabel(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGroupDisplayLabelSkipsWalletPlaceholderFallback(t *testing.T) {
	user := User{TelegramID: 12}
	if got := user.GroupDisplayLabelOr("ghost_tg_21"); got != "道友" {
		t.Errorf("stale wallet placeholder displayed as %q", got)
	}
	if got := user.GroupDisplayLabelOr("ghost_tg_fan"); got != "ghost_tg_fan" {
		t.Errorf("Telegram name displayed as %q", got)
	}
	if got := user.GroupDisplayLabelOr("tg_12"); got != "道友" {
		t.Errorf("ID-based placeholder displayed as %q", got)
	}
	if got := user.GroupDisplayLabelOr("@tg_12"); got != "@tg_12" {
		t.Errorf("Telegram handle displayed as %q", got)
	}
}
