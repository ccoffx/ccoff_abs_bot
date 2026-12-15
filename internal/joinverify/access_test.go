package joinverify

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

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
	*now = now.Add(refreshInterval)
	for id, p := range s.duePasses() {
		s.refreshPass(id, p)
	}
	if f.calls["getChatMember"] != 4 || !s.verified(1) {
		t.Fatal("refresh did not renew access")
	}
	f.channel[1] = member{Status: "left"}
	*now = now.Add(refreshInterval)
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
	*now = now.Add(refreshInterval)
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
	*now = now.Add(refreshInterval)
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

func TestIdleAccessEvicted(t *testing.T) {
	s, f, now := fixture(t)
	f.group[1] = member{Status: "administrator"}
	if ok, hint := s.Check(1); !ok {
		t.Fatal(hint)
	}
	for range 3 {
		*now = now.Add(10 * time.Minute)
		for id, p := range s.duePasses() {
			s.refreshPass(id, p)
		}
	}
	if s.verified(1) || f.calls["getChatMember"] != 3 {
		t.Fatal("idle administrator should be evicted, with no channel probes")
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
