package abs

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
)

// ParseListeningDay requires the scoped response to distinguish zero playback
// from missing data. It ignores any values outside the requested day.
func ParseListeningDay(body []byte, day string) (float64, error) {
	var response struct {
		Days map[string]json.RawMessage `json:"days"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return 0, fmt.Errorf("ABS_DAILY_INVALID_RESPONSE")
	}
	value, present := response.Days[day]
	if !present {
		return 0, fmt.Errorf("ABS_DAILY_MISSING_DAY: %s", day)
	}
	var seconds *float64
	if err := json.Unmarshal(value, &seconds); err != nil || seconds == nil || *seconds < 0 || math.IsNaN(*seconds) || math.IsInf(*seconds, 0) {
		return 0, fmt.Errorf("ABS_DAILY_INVALID_VALUE: %s", day)
	}
	return *seconds, nil
}

// FetchListeningDay requests and validates exactly one ABS source date. The
// status remains available to callers for diagnostics and preflight output.
func (c *AbsClient) FetchListeningDay(absID, day string) (float64, int, error) {
	body, status, err := c.SendRequest(http.MethodGet, AbsUserListeningDaysPath(absID, day), nil)
	if err != nil {
		return 0, status, err
	}
	if status != http.StatusOK {
		return 0, status, &AbsAPIError{Operation: fmt.Sprintf("ABS_STATUS_%d", status), StatusCode: status}
	}
	seconds, err := ParseListeningDay(body, day)
	return seconds, status, err
}
