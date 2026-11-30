package game

import (
	"testing"
	"time"
)

func TestSessionPlaybackPositionDoesNotCreateRetreatEvidence(t *testing.T) {
	for _, body := range []string{
		`{"sessions":[{"id":"session","startedAt":"2026-10-27T23:30:00+08:00","updatedAt":"2026-10-28T00:30:00+08:00","currentTime":3600,"isPlaying":true}]}`,
		`{"sessions":[{"id":"session","startedAt":"2026-10-27T23:30:00+08:00","updatedAt":"2026-10-28T00:30:00+08:00","timeListening":null,"currentTime":3600,"isPlaying":true}]}`,
	} {
		raw, err := parseABSSessionsPayload([]byte(body))
		if err != nil || len(raw) != 1 {
			t.Fatalf("parse sessions: %v, %v", raw, err)
		}
		session, ok := parseABSListeningSession(raw[0])
		if !ok || session.UpdatedAt.Sub(session.StartedAt) != time.Hour || rewardSessionSeconds(session, session.StartedAt, session.UpdatedAt) != 0 {
			t.Fatalf("missing or null duration became playback: %+v", session)
		}
	}
}

func TestABSSessionsResponseContract(t *testing.T) {
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{`{"sessions":[]}`, true},
		{`{"sessions":[{"id":"session","userId":"account"}]}`, true},
		{`[]`, false},
		{`{"data":[]}`, false},
		{`{"items":[]}`, false},
		{`{"results":[]}`, false},
		{`{"sessions":null}`, false},
	} {
		_, err := parseABSSessionsPayload([]byte(tc.body))
		if (err == nil) != tc.valid {
			t.Errorf("body=%s err=%v", tc.body, err)
		}
	}
}
