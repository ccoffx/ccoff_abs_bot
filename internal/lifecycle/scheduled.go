package lifecycle

import (
	"errors"
	"sync"
)

// Only active scheduler work occupies entries. This guard covers pre-transaction
// work such as fetching trial statistics, before a durable claim exists.
// Callers retry on their own cadence without holding up unrelated accounts.
var scheduledAccounts sync.Map

var ErrScheduledAccountBusy = errors.New("该账号有其他后台任务正在处理，稍后重试")

func ReserveScheduledAccount(id int64) (func(), error) {
	if _, busy := scheduledAccounts.LoadOrStore(id, struct{}{}); busy {
		return nil, ErrScheduledAccountBusy
	}
	return func() { scheduledAccounts.Delete(id) }, nil
}
