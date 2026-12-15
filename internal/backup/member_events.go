package backup

import (
	"bytes"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

// Snapshot includes pending inbox files in the temporary SQLite copy, keeping
// the existing encrypted archive format. Capture files first: if replay removes
// a file before we read it, its durable database write precedes VACUUM.
// A replay overlapping both snapshots can appear twice (at-least-once delivery).
func Snapshot(db *sql.DB, database, target string) error {
	type event struct {
		botID, updateID int64
		payload         []byte
	}
	var events []event
	parent := filepath.Dir(database)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return err
	}
	prefix := filepath.Base(database) + ".members-"
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		botID, err := strconv.ParseInt(strings.TrimPrefix(entry.Name(), prefix), 10, 64)
		if err != nil || botID <= 0 {
			continue
		}
		dir := filepath.Join(parent, entry.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			id, err := strconv.ParseInt(strings.TrimSuffix(f.Name(), ".json"), 10, 64)
			if err != nil || id < 0 || fmt.Sprintf("%020d.json", id) != f.Name() {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, f.Name()))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			events = append(events, event{botID, id, data})
		}
	}
	if _, err := db.Exec("VACUUM INTO ?", target); err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: abs}
	snapshot, err := sql.Open("sqlite3", u.String()+"?mode=rw&_journal_mode=DELETE")
	if err != nil {
		return err
	}
	defer snapshot.Close()
	tx, err := snapshot.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS backup_member_events (
 bot_id INTEGER NOT NULL, update_id INTEGER NOT NULL, payload BLOB NOT NULL,
 PRIMARY KEY(bot_id,update_id))`); err != nil {
		return err
	}
	for _, e := range events {
		result, err := tx.Exec("INSERT INTO backup_member_events VALUES(?,?,?) ON CONFLICT(bot_id,update_id) DO NOTHING", e.botID, e.updateID, e.payload)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 0 {
			continue
		}
		// A restored database can still contain events awaiting startup replay.
		var archived []byte
		if err := tx.QueryRow("SELECT payload FROM backup_member_events WHERE bot_id=? AND update_id=?", e.botID, e.updateID).Scan(&archived); err != nil {
			return err
		}
		if !bytes.Equal(archived, e.payload) {
			return fmt.Errorf("conflicting member event in snapshot: bot_id=%d update_id=%d", e.botID, e.updateID)
		}
	}
	return tx.Commit()
}

// RestoreMemberEvents runs before polling. Only acknowledge the archived rows
// after the matching bot has durably spooled all of them, including on restart.
func RestoreMemberEvents(db *sql.DB, botID int64, spool func(int64, []byte) error) error {
	var exists bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='backup_member_events')").Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	rows, err := db.Query("SELECT update_id,payload FROM backup_member_events WHERE bot_id=? ORDER BY update_id", botID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			return err
		}
		if err := spool(id, payload); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec("DELETE FROM backup_member_events WHERE bot_id=?", botID)
	return err
}
