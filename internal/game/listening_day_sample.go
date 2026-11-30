package game

import (
	"errors"
	"strings"
	"sync"
	"time"

	"ccoff-abs-bot/internal/abs"
)

var (
	errListeningSampleCapacity = errors.New("LISTENING_SAMPLE_CAPACITY")
	errListeningSampleWindow   = errors.New("LISTENING_SAMPLE_WINDOW_CLOSED")
)

type listeningDaySampleRequest struct {
	AbsUserID string
	Day       string // Empty selects the Beijing date when admitted.
	NotBefore time.Time
	Before    time.Time // Exclusive deadline for starting the request.
	Priority  listeningRequestPriority
	Group     string
	QueueWait time.Duration
	Admitted  func() error // Persists an activity entry attempt before consuming a sample.
}

type listeningDaySample struct {
	Day         string
	Seconds     float64
	RequestedAt time.Time
	CompletedAt time.Time
	HTTPStatus  int
}

type listeningDaySampleKey struct {
	client *abs.AbsClient
	absID  string
	day    string
}

type listeningDaySampleFlight struct {
	done        chan struct{}
	requestedAt time.Time
	sample      listeningDaySample
	err         error
}

var listeningDaySamples = struct {
	sync.Mutex
	flights map[listeningDaySampleKey]*listeningDaySampleFlight
}{flights: make(map[listeningDaySampleKey]*listeningDaySampleFlight)}

func (r listeningDaySampleRequest) allows(at time.Time) bool {
	return !at.Before(r.NotBefore) && (r.Before.IsZero() || at.Before(r.Before))
}

func (r listeningDaySampleRequest) key(client *abs.AbsClient, at time.Time) listeningDaySampleKey {
	day := r.Day
	if day == "" {
		day = SectDayKey(at)
	}
	return listeningDaySampleKey{client: client, absID: r.AbsUserID, day: day}
}

func (flight *listeningDaySampleFlight) await() (listeningDaySample, error) {
	<-flight.done
	return flight.sample, flight.err
}

func sampleListeningDay(r listeningDaySampleRequest) (listeningDaySample, error) {
	client := abs.DefaultClient
	r.AbsUserID = strings.TrimSpace(r.AbsUserID)
	if client == nil || r.AbsUserID == "" || (r.Day != "" && !validDailyListeningDayKey(r.Day)) {
		return listeningDaySample{}, errors.New("LISTENING_SAMPLE_NOT_READY")
	}
	now := time.Now()
	if !r.allows(now) {
		return listeningDaySample{}, errListeningSampleWindow
	}
	key := r.key(client, now)
	listeningDaySamples.Lock()
	flight := listeningDaySamples.flights[key]
	listeningDaySamples.Unlock()
	if flight != nil {
		if r.QueueWait == 0 {
			return listeningDaySample{}, errListeningSampleCapacity
		}
		if r.allows(flight.requestedAt) {
			if r.Admitted != nil {
				if err := r.Admitted(); err != nil {
					return listeningDaySample{}, err
				}
			}
			return flight.await()
		}
	}

	wait := r.QueueWait
	if !r.Before.IsZero() {
		wait = min(wait, time.Until(r.Before))
	}
	gate := listeningSyncSlots
	if !gate.acquire(r.Priority, r.Group, wait) {
		return listeningDaySample{}, errListeningSampleCapacity
	}
	ownsSlot := true
	defer func() {
		if ownsSlot {
			gate.release(r.Group)
		}
	}()
	if !r.allows(time.Now()) {
		return listeningDaySample{}, errListeningSampleWindow
	}
	if r.Admitted != nil {
		if err := r.Admitted(); err != nil {
			return listeningDaySample{}, err
		}
	}

	// Recheck after admission. A compatible request may have started while
	// this caller was queued. Release its slot before joining that request.
	listeningDaySamples.Lock()
	now = time.Now()
	if !r.allows(now) {
		listeningDaySamples.Unlock()
		return listeningDaySample{}, errListeningSampleWindow
	}
	key = r.key(client, now)
	flight = listeningDaySamples.flights[key]
	if flight != nil && (r.QueueWait == 0 || r.allows(flight.requestedAt)) {
		listeningDaySamples.Unlock()
		if r.QueueWait == 0 {
			return listeningDaySample{}, errListeningSampleCapacity
		}
		gate.release(r.Group)
		ownsSlot = false
		return flight.await()
	}
	flight = &listeningDaySampleFlight{
		done: make(chan struct{}), requestedAt: now,
		err: errors.New("LISTENING_SAMPLE_INTERRUPTED"),
	}
	listeningDaySamples.flights[key] = flight
	listeningDaySamples.Unlock()
	defer func() {
		listeningDaySamples.Lock()
		if listeningDaySamples.flights[key] == flight {
			delete(listeningDaySamples.flights, key)
		}
		close(flight.done)
		listeningDaySamples.Unlock()
	}()
	seconds, status, err := client.FetchListeningDay(r.AbsUserID, key.day)
	flight.sample = listeningDaySample{Day: key.day, Seconds: seconds, HTTPStatus: status, RequestedAt: now, CompletedAt: time.Now()}
	flight.err = err
	return flight.sample, flight.err
}
