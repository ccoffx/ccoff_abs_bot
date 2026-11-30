package game

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type observedListeningDaySample struct {
	sample listeningDaySample
	err    error
}

func startListeningDaySample(request listeningDaySampleRequest) <-chan observedListeningDaySample {
	done := make(chan observedListeningDaySample, 1)
	go func() {
		sample, err := sampleListeningDay(request)
		done <- observedListeningDaySample{sample, err}
	}()
	return done
}

func TestListeningDaySampleSharesOnlyCompatibleRequests(t *testing.T) {
	firstStarted, releaseFirst := make(chan struct{}), make(chan struct{})
	var release sync.Once
	var calls atomic.Int64
	bossEvidenceServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/users/abs1/listening-days" || r.URL.Query().Get("day") == "" {
			t.Errorf("unexpected daily request: %s", r.URL)
		}
		call := calls.Add(1)
		if call == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		fmt.Fprintf(w, `{"days":{%q:%d}}`, r.URL.Query().Get("day"), call*60)
	})
	t.Cleanup(func() { release.Do(func() { close(releaseFirst) }) })
	request := listeningDaySampleRequest{AbsUserID: "abs1", Priority: listeningRequestNormal, QueueWait: time.Second}
	first := startListeningDaySample(request)
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("ordinary request did not start")
	}

	shared := request
	shared.Priority = listeningRequestLive
	joined := make(chan struct{})
	shared.Admitted = func() error { close(joined); return nil }
	second := startListeningDaySample(shared)
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("compatible activity did not join")
	}

	immediate := request
	immediate.QueueWait = 0
	if _, err := sampleListeningDay(immediate); !errors.Is(err, errListeningSampleCapacity) {
		t.Fatalf("immediate command waited on another flight: %v", err)
	}
	fresh := request
	fresh.Priority, fresh.NotBefore = listeningRequestEntry, time.Now()
	newSample, err := sampleListeningDay(fresh)
	if err != nil || newSample.Seconds != 120 || newSample.RequestedAt.Before(fresh.NotBefore) {
		t.Fatalf("entry accepted an older request: %+v, %v", newSample, err)
	}
	release.Do(func() { close(releaseFirst) })
	original, same := <-first, <-second
	if original.err != nil || same.err != nil || calls.Load() != 2 || original.sample != same.sample || same.sample.Seconds != 60 {
		t.Fatalf("compatible callers did not share a sample: first=%+v second=%+v calls=%d", original, same, calls.Load())
	}

	closed := request
	closed.Day, closed.Before = "2026-10-28", time.Now()
	if _, err := sampleListeningDay(closed); !errors.Is(err, errListeningSampleWindow) || calls.Load() != 2 {
		t.Fatalf("a closed window requested ABS: %v, calls=%d", err, calls.Load())
	}
	closed.Before = time.Time{}
	past, err := sampleListeningDay(closed)
	if err != nil || past.Day != closed.Day || past.Seconds != 180 {
		t.Fatalf("day close did not request the designated source date: %+v, %v", past, err)
	}
}
