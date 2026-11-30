package abs

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
)

type ListeningBookStat struct {
	Title       string  `json:"title"`
	ListenCount int     `json:"listenCount"`
	TotalTime   float64 `json:"totalTime"`
}

func AbsUserListeningBooksPath(absUserID, start, end string) string {
	query := url.Values{"start": {start}, "end": {end}}
	return AbsUserPath(absUserID) + "/listening-books?" + query.Encode()
}

func ParseListeningBooks(body []byte) ([]ListeningBookStat, int, error) {
	var payload struct {
		Books           []ListeningBookStat `json:"books"`
		InvalidSessions *int                `json:"invalidSessions"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, 0, err
	}
	if payload.Books == nil || payload.InvalidSessions == nil || *payload.InvalidSessions < 0 {
		return nil, 0, fmt.Errorf("invalid listening-books response")
	}
	titles := make(map[string]bool, len(payload.Books))
	for _, book := range payload.Books {
		if book.Title == "" || titles[book.Title] || book.ListenCount <= 0 || book.TotalTime <= 0 || math.IsInf(book.TotalTime, 0) || math.IsNaN(book.TotalTime) {
			return nil, 0, fmt.Errorf("invalid listening-books aggregate")
		}
		titles[book.Title] = true
	}
	return payload.Books, *payload.InvalidSessions, nil
}
