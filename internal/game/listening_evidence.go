package game

import (
	"math"
	"time"
)

// guaranteedSessionSeconds returns the minimum playback that must fall inside
// the window, even if every possible pause occurred there. Unknown or invalid
// timestamps cannot establish playback evidence.
func guaranteedSessionSeconds(session absListeningSession, start, end time.Time) float64 {
	if !session.HasListeningTime || session.StartedAt.IsZero() || session.UpdatedAt.IsZero() ||
		!session.UpdatedAt.After(session.StartedAt) || session.ListeningSeconds <= 0 ||
		math.IsNaN(session.ListeningSeconds) || math.IsInf(session.ListeningSeconds, 0) {
		return 0
	}
	wall := session.UpdatedAt.Sub(session.StartedAt).Seconds()
	if session.ListeningSeconds > wall {
		return 0
	}
	if start.Before(session.StartedAt) {
		start = session.StartedAt
	}
	if end.After(session.UpdatedAt) {
		end = session.UpdatedAt
	}
	if !end.After(start) {
		return 0
	}
	overlap := end.Sub(start).Seconds()
	return math.Max(0, session.ListeningSeconds-(wall-overlap))
}

// rewardSessionSeconds tolerates small client/server clock skew without
// crediting more than the session wall time.
func rewardSessionSeconds(session absListeningSession, start, end time.Time) float64 {
	wall := session.UpdatedAt.Sub(session.StartedAt).Seconds()
	if session.ListeningSeconds > wall+(2*time.Minute).Seconds() {
		return 0
	}
	session.ListeningSeconds = math.Min(session.ListeningSeconds, wall)
	return guaranteedSessionSeconds(session, start, end)
}
