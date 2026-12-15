package metrics

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var turns struct {
	sync.Mutex
	messages, blocked, callbacks, blockedCallbacks int
	samples                                        [1024]int64
	next, size                                     int
}
var rejectedCallbacks atomic.Uint64
var pendingMemberEvents atomic.Int64

func SetPendingMemberEvents(n int) { pendingMemberEvents.Store(int64(n)) }
func CallbackRejected()            { rejectedCallbacks.Add(1) }
func RecordTurns(messages, blocked, callbacks, blockedCallbacks int) {
	turns.Lock()
	turns.messages, turns.blocked, turns.callbacks, turns.blockedCallbacks = messages, blocked, callbacks, blockedCallbacks
	turns.Unlock()
}

func RecordQueueWait(wait time.Duration) {
	turns.Lock()
	turns.samples[turns.next] = wait.Milliseconds()
	turns.next = (turns.next + 1) % len(turns.samples)
	turns.size = min(len(turns.samples), turns.size+1)
	turns.Unlock()
}

func queueReport() string {
	turns.Lock()
	samples := slices.Clone(turns.samples[:turns.size])
	m, b, c, bc := turns.messages, turns.blocked, turns.callbacks, turns.blockedCallbacks
	turns.Unlock()
	slices.Sort(samples)
	percentile := func(p int) int64 {
		if len(samples) == 0 {
			return 0
		}
		return samples[(len(samples)*p+99)/100-1]
	}
	return fmt.Sprintf("消息在途/等前序：%d/%d，回调在途/等前序/拒绝：%d/%d/%d，等待 P95/P99：%d/%dms，成员事件积压：%d\n", m, b, c, bc, rejectedCallbacks.Load(), percentile(95), percentile(99), pendingMemberEvents.Load())
}
