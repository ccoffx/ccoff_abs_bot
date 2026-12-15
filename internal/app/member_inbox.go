package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/joinverify"
	"ccoff-abs-bot/internal/metrics"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	"ccoff-abs-bot/internal/titles"
)

// The polling loop is the only producer. During a database outage, keep
// subsequent member events in delivery order on the persistent data volume.
type memberInbox struct {
	dir         string
	pending     atomic.Int64
	files       sync.Mutex // serialize duplicate checks with quarantine, never delivery
	quarantined int
	alertFiles  map[string]struct{}
	deliver     func(tgbotapi.Update) error
}

func pendingMemberFile(entry os.DirEntry) bool {
	return entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json")
}

func newMemberInbox(dir string, deliver func(tgbotapi.Update) error) (*memberInbox, error) {
	q := &memberInbox{dir: dir, deliver: deliver, alertFiles: make(map[string]struct{})}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), ".quarantine-") && strings.HasSuffix(e.Name(), ".pending") {
			q.alertFiles[filepath.Join(dir, e.Name())] = struct{}{}
			q.quarantined++
		}
		if pendingMemberFile(e) {
			q.pending.Add(1)
		}
	}
	metrics.SetPendingMemberEvents(int(q.pending.Load()))
	return q, nil
}

func persistMemberUpdate(u tgbotapi.Update) error {
	if err := titles.HandleMemberUpdate(u.ChatMember); err != nil {
		return err
	}
	if joinVerification != nil {
		return joinVerification.Enqueue(u)
	}
	return nil
}

func validMemberUpdate(u tgbotapi.Update) bool {
	return u.UpdateID >= 0 && telegram.ValidMemberChange(u.ChatMember)
}

func decodeMemberUpdate(data []byte, name string) (tgbotapi.Update, bool) {
	var u tgbotapi.Update
	if err := json.Unmarshal(data, &u); err != nil {
		return u, false
	}
	return u, validMemberUpdate(u) && name == fmt.Sprintf("%020d.json", u.UpdateID)
}

func (q *memberInbox) accept(u tgbotapi.Update) error {
	if q.pending.Load() == 0 && validMemberUpdate(u) {
		if err := q.deliver(u); err == nil {
			return nil
		} else {
			log.Printf("成员事件转入本地重试队列: %s", textfmt.FormatPlainError(err))
		}
	}
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return q.spool(int64(u.UpdateID), data)
}

func (q *memberInbox) spool(id int64, data []byte) error {
	if err := os.MkdirAll(q.dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(q.dir, fmt.Sprintf("%020d.json", id))
	q.files.Lock()
	defer q.files.Unlock()
	// A link to matching bytes is not a durable copy in the inbox.
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("成员事件路径不是普通文件: %s", path)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if existing, err := os.ReadFile(path); err == nil {
		if bytes.Equal(existing, data) {
			return syncInboxDir(q.dir)
		}
		// A matching filename alone cannot acknowledge a restored event.
		// Keep both sources intact if two different valid events claim one ID.
		if local, ok := decodeMemberUpdate(existing, filepath.Base(path)); ok {
			incoming, valid := decodeMemberUpdate(data, filepath.Base(path))
			if !valid {
				return q.isolatePayload(filepath.Base(path), data)
			}
			if reflect.DeepEqual(local, incoming) {
				return syncInboxDir(q.dir)
			}
			return fmt.Errorf("成员事件 %d 与本地有效记录冲突，已保留原始数据", id)
		}
		if err := q.quarantine(path, existing); err != nil {
			return err
		}
		metrics.SetPendingMemberEvents(int(q.pending.Add(-1)))
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := writeInboxFile(path, data); err != nil {
		return err
	}
	metrics.SetPendingMemberEvents(int(q.pending.Add(1)))
	return syncInboxDir(q.dir)
}

// The same record can arrive from a retry, replay or a restored snapshot.
// Never replace a file an operator may already have repaired. The caller
// holds files until both the payload and its parent directories are durable.
func (q *memberInbox) isolatePayload(name string, data []byte) error {
	root := filepath.Join(q.dir, "quarantine")
	base := fmt.Sprintf("event-%x", sha256.Sum256(data))
	for i := 0; ; i++ {
		dir := filepath.Join(root, base)
		if i > 0 {
			dir += fmt.Sprintf("-%d", i)
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		created := err == nil
		if os.IsExist(err) {
			info, statErr := os.Lstat(path)
			if statErr != nil {
				return statErr
			}
			if !info.Mode().IsRegular() {
				continue
			}
			existing, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if !bytes.Equal(existing, data) {
				continue
			}
			// Retry sync as the preceding attempt may have failed after writing.
			f, err = os.Open(path)
		}
		if err != nil {
			return err
		}
		if created {
			_, err = f.Write(data)
		}
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		for _, d := range []string{dir, root, q.dir} {
			if err := syncInboxDir(d); err != nil {
				return err
			}
		}
		return q.queueQuarantineAlert(filepath.Base(dir), name)
	}
}

// Called under files after all payload syncs succeed, including on retry.
// The marker survives restart, and is acknowledged only after notification.
func (q *memberInbox) queueQuarantineAlert(dir, name string) error {
	key := fmt.Sprintf(".quarantine-%x", sha256.Sum256([]byte(filepath.Join(dir, name))))
	path := filepath.Join(q.dir, key+".pending")
	if _, exists := q.alertFiles[path]; exists {
		return nil
	}
	if _, err := os.Stat(path + ".sent"); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := writeInboxFile(path, nil); err != nil {
		return err
	}
	if err := syncInboxDir(q.dir); err != nil {
		return err
	}
	q.alertFiles[path] = struct{}{}
	q.quarantined = len(q.alertFiles)
	log.Printf("已隔离异常成员事件: %s/%s", dir, name)
	return nil
}

// Never hold the file lock over Telegram I/O. An event added while sending
// is left pending for the next notification.
func (q *memberInbox) notifyQuarantine(send func(int) bool) bool {
	q.files.Lock()
	batch := make([]string, 0, len(q.alertFiles))
	for path := range q.alertFiles {
		batch = append(batch, path)
	}
	q.files.Unlock()
	if len(batch) == 0 {
		return false
	}
	if !send(len(batch)) {
		return true
	}
	q.files.Lock()
	defer q.files.Unlock()
	for _, path := range batch {
		if err := os.Rename(path, path+".sent"); err != nil {
			log.Printf("隔离告警确认失败: %v", err)
			continue
		}
		delete(q.alertFiles, path)
	}
	q.quarantined = len(q.alertFiles)
	if err := syncInboxDir(q.dir); err != nil {
		log.Printf("隔离告警确认同步失败: %v", err)
	}
	return true
}

func writeInboxFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".event-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func syncInboxDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (q *memberInbox) readPending(path string) (tgbotapi.Update, bool, error) {
	q.files.Lock()
	defer q.files.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return tgbotapi.Update{}, false, err
	}
	u, valid := decodeMemberUpdate(data, filepath.Base(path))
	if !valid {
		return u, false, q.quarantine(path, data)
	}
	return u, true, nil
}

func (q *memberInbox) replay() error {
	if q.pending.Load() == 0 {
		return nil
	}
	entries, err := os.ReadDir(q.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !pendingMemberFile(entry) {
			continue
		}
		path := filepath.Join(q.dir, entry.Name())
		u, valid, err := q.readPending(path)
		if err != nil {
			return err
		}
		if valid {
			if err := q.deliver(u); errors.Is(err, joinverify.ErrRepairConflict) {
				q.files.Lock()
				data, readErr := os.ReadFile(path)
				if readErr == nil {
					readErr = q.quarantine(path, data)
				}
				q.files.Unlock()
				if readErr != nil {
					return readErr
				}
			} else if err != nil {
				return err
			} else if err := os.Remove(path); err != nil {
				return err
			}
		}
		metrics.SetPendingMemberEvents(int(q.pending.Add(-1)))
	}
	return nil
}

func (q *memberInbox) quarantine(path string, data []byte) error {
	if err := q.isolatePayload(filepath.Base(path), data); err != nil {
		return err
	}
	return os.Remove(path)
}

func (q *memberInbox) run(bot *tgbotapi.BotAPI) {
	var alerted, quarantineAlert time.Time
	for {
		if err := q.replay(); err != nil {
			log.Printf("成员事件重试失败: %s", textfmt.FormatPlainError(err))
			if time.Since(alerted) > time.Hour {
				alerted = time.Now()
				telegram.NotifySuperAdminsPlain(bot, "成员事件持久化异常，已暂存到本地。请检查数据库及磁盘状态。")
			}
		}
		if time.Since(quarantineAlert) >= time.Hour && q.notifyQuarantine(func(count int) bool {
			return telegram.NotifySuperAdminsPlain(bot, fmt.Sprintf("已隔离 %d 条损坏或冲突的成员事件，其他事件继续处理。请检查成员事件目录下的 quarantine 并核对群成员状态。", count))
		}) {
			quarantineAlert = time.Now()
		}
		time.Sleep(telegram.TelegramPollRetryDelay)
	}
}
