package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotDetectsConflictingPendingEvent(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "bot.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE backup_member_events(bot_id INTEGER,update_id INTEGER,payload BLOB,PRIMARY KEY(bot_id,update_id))`); err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"update_id":1}`)
	if _, err := db.Exec("INSERT INTO backup_member_events VALUES(7,1,?)", payload); err != nil {
		t.Fatal(err)
	}
	dir := path + ".members-7"
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "00000000000000000001.json")
	if err := os.WriteFile(file, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Snapshot(db, path, filepath.Join(root, "same.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"update_id":1,"chat_member":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Snapshot(db, path, filepath.Join(root, "different.db")); err == nil {
		t.Fatal("snapshot silently dropped a conflicting event")
	}
}
