package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ccoff-abs-bot/internal/backup"
	"ccoff-abs-bot/internal/joinverify"
	"ccoff-abs-bot/internal/operations"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestMemberInboxRecoversInOrder(t *testing.T) {
	dir := t.TempDir()
	q, err := newMemberInbox(dir, func(tgbotapi.Update) error { return errors.New("offline") })
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{9, 9, 10} {
		if err := q.accept(inboxTestUpdate(id)); err != nil {
			t.Fatal(err)
		}
	}
	if q.pending.Load() != 2 || q.replay() == nil {
		t.Fatal("lost pending event")
	}
	var seen []int
	q, err = newMemberInbox(dir, func(u tgbotapi.Update) error { seen = append(seen, u.UpdateID); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	if q.pending.Load() != 0 || len(seen) != 2 || seen[0] != 9 || seen[1] != 10 {
		t.Fatal(seen)
	}
}

func TestMemberInboxQuarantinesCorruptionAndContinues(t *testing.T) {
	dir := t.TempDir()
	for file, payload := range map[string]string{"00000000000000000001.json": "{", "00000000000000000002.json": `{"update_id":2}`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(payload), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var seen []int
	q, err := newMemberInbox(dir, func(u tgbotapi.Update) error { seen = append(seen, u.UpdateID); return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{3, 4} {
		if err := q.accept(inboxTestUpdate(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != 3 || seen[1] != 4 || q.pending.Load() != 0 {
		t.Fatal(seen, q.pending.Load())
	}
	entries, err := os.ReadDir(filepath.Join(dir, "quarantine"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("missing quarantined files: %v %v", entries, err)
	}
	q, err = newMemberInbox(dir, q.deliver)
	if err != nil || q.pending.Load() != 0 {
		t.Fatalf("quarantined files were requeued: %v", err)
	}
}

func inboxTestUpdate(id int) tgbotapi.Update {
	return tgbotapi.Update{UpdateID: id, ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat: tgbotapi.Chat{ID: -123}, NewChatMember: tgbotapi.ChatMember{User: &tgbotapi.User{ID: 7}, Status: "member"},
	}}
}

func TestMemberInboxMissingUser(t *testing.T) {
	q, err := newMemberInbox(t.TempDir(), func(tgbotapi.Update) error { t.Fatal("delivered incomplete event"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	u := inboxTestUpdate(42)
	u.ChatMember.NewChatMember.User = nil
	if err := q.accept(u); err != nil {
		t.Fatal(err)
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	if q.quarantined != 1 || q.pending.Load() != 0 {
		t.Fatal(q.quarantined, q.pending.Load())
	}
}

func TestMemberInboxRestoreConflict(t *testing.T) {
	for _, damaged := range []string{"local", "archive"} {
		t.Run(damaged, func(t *testing.T) { checkMemberRestore(t, damaged) })
	}
}

func checkMemberRestore(t *testing.T, damaged string) {
	p := filepath.Join(t.TempDir(), "data.db")
	db, err := sql.Open("sqlite3", p)
	if err != nil {
		t.Fatal(err)
	}
	if err := operations.StampCompatibility(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dir := p + ".members-123"
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "00000000000000000042.json")
	data := []byte(`{"update_id":42,"chat_member":{"chat":{"id":-123},"new_chat_member":{"user":{"id":7},"status":"member"}}}`)
	archived, local := data, []byte("{")
	if damaged == "archive" {
		archived, local = local, archived
	}
	if err := os.WriteFile(file, archived, 0600); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("x", 64)
	archive := p + ".enc"
	if err := operations.Backup(p, archive, key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, local, 0600); err != nil {
		t.Fatal(err)
	}
	if err := operations.Restore(archive, p, key); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite3", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seen := 0
	q, err := newMemberInbox(dir, func(u tgbotapi.Update) error {
		if u.UpdateID != 42 || u.ChatMember.NewChatMember.User.ID != 7 {
			t.Fatal(u)
		}
		seen++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A failed quarantine must leave the archive record available for retry.
	blocker := filepath.Join(dir, "quarantine")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := backup.RestoreMemberEvents(db, 123, q.spool); err == nil {
		t.Fatal("restore succeeded without preserving the damaged file")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := backup.RestoreMemberEvents(db, 123, q.spool); err != nil {
		t.Fatal(err)
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("select count(*) from backup_member_events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "quarantine", "event-*", filepath.Base(file)))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || string(raw) != "{" {
		t.Fatal("damaged payload not preserved", err)
	}
	if seen != 1 || n != 0 || q.quarantined != 1 || q.pending.Load() != 0 {
		t.Fatal(seen, n, q.quarantined, q.pending.Load())
	}
}

func TestMemberInboxValidConflict(t *testing.T) {
	q, err := newMemberInbox(t.TempDir(), func(tgbotapi.Update) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	u := inboxTestUpdate(42)
	data, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.spool(42, data); err != nil {
		t.Fatal(err)
	}
	if err := q.spool(42, append(data, ' ')); err != nil {
		t.Fatal(err)
	}
	u.ChatMember.NewChatMember.User.ID++
	if err := q.accept(u); err == nil {
		t.Fatal("different valid payload acknowledged")
	}
	got, err := os.ReadFile(filepath.Join(q.dir, "00000000000000000042.json"))
	if err != nil || string(got) != string(data) || q.pending.Load() != 1 {
		t.Fatal("local event changed", err)
	}
}

func TestMemberInboxStatusValidation(t *testing.T) {
	var seen []string
	q, err := newMemberInbox(t.TempDir(), func(u tgbotapi.Update) error {
		seen = append(seen, u.ChatMember.NewChatMember.Status)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, status := range []string{" ", "unknown", "left ", "member"} {
		u := inboxTestUpdate(i + 1)
		u.ChatMember.NewChatMember.Status = status
		if i == 3 {
			u.ChatMember.OldChatMember.Status = "invalid"
		}
		if err := q.accept(u); err != nil {
			t.Fatal(err)
		}
	}
	for i, status := range []string{"creator", "administrator", "member", "restricted", "left", "kicked"} {
		u := inboxTestUpdate(i + 5)
		u.ChatMember.NewChatMember.Status = status
		if err := q.accept(u); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	if q.pending.Load() != 0 || q.quarantined != 4 || strings.Join(seen, ",") != "creator,administrator,member,restricted,left,kicked" {
		t.Fatal(q.quarantined, seen)
	}
}

func TestRepeatedIsolationPreservesEdits(t *testing.T) {
	dir := t.TempDir()
	seen := 0
	q, err := newMemberInbox(dir, func(tgbotapi.Update) error { seen++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	good, err := json.Marshal(inboxTestUpdate(42))
	if err != nil {
		t.Fatal(err)
	}
	if err = q.spool(42, good); err != nil {
		t.Fatal(err)
	}
	repeat := func() {
		t.Helper()
		for range 2 {
			if err := q.spool(42, []byte("{")); err != nil {
				t.Fatal(err)
			}
		}
	}
	files := func(want int) []string {
		t.Helper()
		names, err := filepath.Glob(filepath.Join(dir, "quarantine", "event-*", "*.json"))
		if err != nil || len(names) != want || q.quarantined != want {
			t.Fatal(names, q.quarantined, err)
		}
		return names
	}
	repeat()
	original := files(1)[0]
	if err := os.WriteFile(original, good, 0600); err != nil {
		t.Fatal(err)
	}
	repeat()
	for _, path := range files(2) {
		if path == original {
			continue
		}
		moved := filepath.Join(t.TempDir(), "moved")
		if err := os.Rename(path, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, path); err != nil {
			t.Fatal(err)
		}
	}
	repeat()
	files(3)
	if got, err := os.ReadFile(original); err != nil || string(got) != string(good) {
		t.Fatal("edited file overwritten", err)
	}
	if err := q.replay(); err != nil || seen != 1 || q.pending.Load() != 0 {
		t.Fatal(err, seen, q.pending.Load())
	}
	if err := q.spool(42, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	files(3)
}

func TestQuarantineNotificationRetry(t *testing.T) {
	dir := t.TempDir()
	open := func() *memberInbox {
		q, err := newMemberInbox(dir, func(tgbotapi.Update) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	q := open()
	for _, id := range []int{42, 43} {
		data, err := json.Marshal(inboxTestUpdate(id))
		if err != nil {
			t.Fatal(err)
		}
		if err := q.spool(int64(id), data); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(dir, "quarantine")
	if err := os.Mkdir(root, 0300); err != nil {
		t.Fatal(err)
	}
	err := q.spool(42, []byte("{"))
	if e := os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	// Root may bypass the missing read bit. In either case the retry must
	// produce exactly one alert, even across a restart.
	if err != nil && q.quarantined != 0 {
		t.Fatal("notified before sync")
	}
	q = open()
	if err := q.spool(42, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if !q.notifyQuarantine(func(n int) bool {
		if n != 1 {
			t.Fatal(n)
		}
		return false
	}) {
		t.Fatal("no retry")
	}
	q = open()
	if !q.notifyQuarantine(func(n int) bool {
		if n != 1 {
			t.Fatal(n)
		}
		if err := q.spool(43, []byte("{")); err != nil {
			t.Fatal(err)
		}
		return true
	}) {
		t.Fatal("lost pending notification")
	}
	q = open()
	if err := q.spool(42, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if !q.notifyQuarantine(func(n int) bool {
		if n != 1 {
			t.Fatal(n)
		}
		return true
	}) {
		t.Fatal("lost concurrent notification")
	}
	if open().quarantined != 0 {
		t.Fatal("acknowledged alerts reappeared")
	}
}

func TestRepairConflictDoesNotBlockReplay(t *testing.T) {
	seen := 0
	q, err := newMemberInbox(t.TempDir(), func(u tgbotapi.Update) error {
		if u.UpdateID == 42 {
			return joinverify.ErrRepairConflict
		}
		seen++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{42, 43} {
		if err := q.accept(inboxTestUpdate(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.replay(); err != nil || seen != 1 || q.pending.Load() != 0 || q.quarantined != 1 {
		t.Fatal(err, seen, q.pending.Load(), q.quarantined)
	}
}

func TestMemberInboxSkipsNonRegularEntries(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "000.json"), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(inboxTestUpdate(1))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "event")
	if err := os.WriteFile(target, data, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "00000000000000000001.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	seen := 0
	q, err := newMemberInbox(dir, func(u tgbotapi.Update) error { seen = u.UpdateID; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := q.spool(1, data); err == nil {
		t.Error("acknowledged a symlink as a durable event")
	}
	data, err = json.Marshal(inboxTestUpdate(2))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.spool(2, data); err != nil {
		t.Fatal(err)
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	if seen != 2 || q.pending.Load() != 0 {
		t.Fatal(seen, q.pending.Load())
	}
}

func TestMemberInboxRejectsMixedIdentities(t *testing.T) {
	q, err := newMemberInbox(t.TempDir(), func(tgbotapi.Update) error { t.Fatal("delivered mixed identities"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	u := inboxTestUpdate(1)
	u.ChatMember.OldChatMember = tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: 8}}
	if err := q.accept(u); err != nil {
		t.Fatal(err)
	}
	if err := q.replay(); err != nil {
		t.Fatal(err)
	}
	if q.quarantined != 1 {
		t.Fatal(q.quarantined)
	}
}
