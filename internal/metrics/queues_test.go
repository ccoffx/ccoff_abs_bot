package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestQueueReportIncludesBlockedTurnsAndRecentPercentiles(t *testing.T) {
	RecordTurns(8, 6, 5, 4)
	defer RecordTurns(0, 0, 0, 0)
	for range 1024 {
		RecordQueueWait(5 * time.Second)
	}
	for range 1024 {
		RecordQueueWait(2 * time.Millisecond)
	}
	report := queueReport()
	for _, want := range []string{"8/6", "5/4/", "2/2ms"} {
		if !strings.Contains(report, want) {
			t.Fatalf("missing %s in %s", want, report)
		}
	}
}
