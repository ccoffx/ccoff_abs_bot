package joinverify

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func advanceActiveUserToRefresh(t *testing.T, s *Service, now *time.Time) {
	t.Helper()
	*now = now.Add(refreshInterval - 2*time.Hour)
	if !s.verified(1) || len(s.duePasses()) != 0 {
		t.Fatal("pass expired or refreshed prematurely")
	}
	*now = now.Add(2 * time.Hour)
}

func TestAccessRecheckAndMissedUnsubscribe(t *testing.T) {
	s, f, now := fixture(t)
	f.channel[1] = member{Status: "member"}
	for range 10 {
		if ok, hint := s.Check(1); !ok {
			t.Fatal(hint)
		}
	}
	if f.calls["getChatMember"] != 2 || len(s.duePasses()) != 0 {
		t.Fatal("expected one initial group/channel check")
	}
	advanceActiveUserToRefresh(t, s, now)
	for id, p := range s.duePasses() {
		s.refreshPass(id, p)
	}
	if f.calls["getChatMember"] != 4 || !s.verified(1) {
		t.Fatal("refresh did not renew access")
	}
	f.channel[1] = member{Status: "left"}
	advanceActiveUserToRefresh(t, s, now)
	for id, p := range s.duePasses() {
		s.refreshPass(id, p)
	}
	if s.verified(1) || f.calls["restrictChatMember"] != 0 {
		t.Fatal("background probe must evict without changing permissions")
	}
	if ok, _ := s.Check(1); ok || record(t, s, 1).State != "pending" {
		t.Fatal("missed unsubscribe did not require verification")
	}
}

func TestRefreshTimeoutCannotExtendAccess(t *testing.T) {
	s, f, now := fixture(t)
	f.channel[1] = member{Status: "member"}
	if ok, hint := s.Check(1); !ok {
		t.Fatal(hint)
	}
	start := *now
	f.fail["getChatMember:-100"] = 10
	advanceActiveUserToRefresh(t, s, now)
	for id, p := range s.duePasses() {
		s.refreshPass(id, p)
	}
	if ok, _ := s.Check(1); !ok || f.calls["getChatMember"] != 3 || len(s.duePasses()) != 0 {
		t.Fatal("transient failure blocked business or retried immediately")
	}
	*now = now.Add(refreshRetry)
	if len(s.duePasses()) != 1 {
		t.Fatal("missing retry")
	}
	*now = start.Add(accessLifetime)
	if ok, _ := s.Check(1); ok || f.calls["restrictChatMember"] != 0 {
		t.Fatal("expired pass must fail closed without punishment")
	}
}

func TestLeaveDuringRefreshCannotRestoreAccess(t *testing.T) {
	s, f, now := fixture(t)
	f.channel[1] = member{Status: "member"}
	if ok, hint := s.Check(1); !ok {
		t.Fatal(hint)
	}
	advanceActiveUserToRefresh(t, s, now)
	f.beforeCall = func(_ string, _ tgbotapi.Params) {
		f.beforeCall = nil
		enqueue(t, s, event(11, -100, 1, 1, "member", "left", *now))
	}
	for id, p := range s.duePasses() {
		s.refreshPass(id, p)
	}
	if s.verified(1) {
		t.Fatal("event was overwritten by an old response")
	}
	f.group[1] = member{Status: "left"}
	if ok, _ := s.Check(1); ok {
		t.Fatal("left member admitted")
	}
}

func TestAccessEveryTwoHoursUsesOneDailyCheck(t *testing.T) {
	s, f, now := fixture(t)
	f.channel[1] = member{Status: "member"}
	start := *now
	for hour := 0; hour <= 22; hour += 2 {
		*now = start.Add(time.Duration(hour) * time.Hour)
		if len(s.duePasses()) != 0 {
			t.Fatalf("unexpected background check at hour %d", hour)
		}
		if ok, hint := s.Check(1); !ok || f.calls["getChatMember"] != 2 {
			t.Fatalf("hour %d: %s lookups=%d", hour, hint, f.calls["getChatMember"])
		}
	}
	*now = start.Add(23*time.Hour + 45*time.Minute)
	for id, p := range s.duePasses() {
		s.refreshPass(id, p)
	}
	if f.calls["getChatMember"] != 4 {
		t.Fatal("expected a single background group/channel check")
	}
	*now = start.Add(24 * time.Hour)
	if ok, _ := s.Check(1); !ok || f.calls["getChatMember"] != 4 {
		t.Fatal("the next click did not reuse the renewed pass")
	}
}

func TestIdleAccessEvicted(t *testing.T) {
	s, f, now := fixture(t)
	f.group[1] = member{Status: "administrator"}
	if ok, hint := s.Check(1); !ok {
		t.Fatal(hint)
	}
	*now = now.Add(24*time.Hour - time.Minute)
	if len(s.duePasses()) != 0 || s.passes[1] == nil {
		t.Fatal("idle pass should be retained without background renewal")
	}
	*now = now.Add(time.Minute)
	if len(s.duePasses()) != 0 || s.passes[1] != nil || f.calls["getChatMember"] != 1 {
		t.Fatal("idle administrator should be evicted without further lookups")
	}
	f.group[1] = member{Status: "left"}
	if ok, _ := s.Check(1); ok || f.calls["getChatMember"] != 2 {
		t.Fatal("expired pass was reused after a missed leave")
	}
}

func TestMemberEventRevokesDailyAccessImmediately(t *testing.T) {
	for _, chatID := range []int64{-100, -200} {
		s, f, now := fixture(t)
		f.channel[1] = member{Status: "member"}
		if ok, hint := s.Check(1); !ok {
			t.Fatal(hint)
		}
		*now = now.Add(2 * time.Hour)
		if chatID == -100 {
			f.group[1] = member{Status: "left"}
		} else {
			f.channel[1] = member{Status: "left"}
		}
		s.InvalidateMemberUpdate(event(21, chatID, 1, 1, "member", "left", *now).ChatMember)
		if ok, _ := s.Check(1); ok {
			t.Fatalf("member event for chat %d failed to revoke access", chatID)
		}
	}
}

func TestLeaveDuringFirstCheckDiscardsResult(t *testing.T) {
	s, f, now := fixture(t)
	f.channel[1] = member{Status: "member"}
	f.beforeCall = func(_ string, _ tgbotapi.Params) {
		f.beforeCall = nil
		enqueue(t, s, event(12, -100, 1, 1, "member", "left", *now))
	}
	if ok, _ := s.Check(1); ok || s.verified(1) {
		t.Fatal("stale group response admitted a departed member")
	}
}
