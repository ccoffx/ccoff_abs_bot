package titles

import (
	"fmt"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/storage"
)

// SQLite triggers cover wallet, binding, repair and game writes, including
// changes made outside the bot. A zero ID invalidates the realm dictionary.
func InitializeDefaultQueue(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("CREATE TABLE IF NOT EXISTS title_default_queue (user_id INTEGER PRIMARY KEY, revision INTEGER NOT NULL)").Error; err != nil {
			return err
		}
		for _, spec := range []struct{ table, key, changed string }{
			{"users", "telegram_id", "OLD.telegram_id IS NOT NEW.telegram_id OR OLD.abs_user_id IS NOT NEW.abs_user_id OR OLD.status IS NOT NEW.status OR OLD.deleted_at IS NOT NEW.deleted_at"},
			{"cultivations", "user_id", "OLD.user_id IS NOT NEW.user_id OR OLD.major_realm IS NOT NEW.major_realm OR OLD.minor_realm IS NOT NEW.minor_realm"},
			{"cultivation_realm_configs", "", "1"},
			{"cultivation_minor_realm_configs", "", "1"},
		} {
			for _, op := range []string{"insert", "update", "delete"} {
				condition := "1"
				if op == "update" {
					condition = spec.changed
				}
				mark := func(prefix string) string {
					id := "0"
					if spec.key != "" {
						id = prefix + "." + spec.key
					}
					return "INSERT INTO title_default_queue(user_id,revision) VALUES(" + id + ",1) ON CONFLICT(user_id) DO UPDATE SET revision=revision+1;"
				}
				body := mark("NEW")
				if op == "delete" {
					body = mark("OLD")
				} else if op == "update" && spec.key != "" {
					body += "INSERT INTO title_default_queue(user_id,revision) SELECT OLD." + spec.key + ",1 WHERE OLD." + spec.key + " IS NOT NEW." + spec.key + " ON CONFLICT(user_id) DO UPDATE SET revision=revision+1;"
				}
				stmt := fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS title_dirty_%s_%s AFTER %s ON %s WHEN %s BEGIN %s END", spec.table, op, op, spec.table, condition, body)
				if err := tx.Exec(stmt).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func refreshChangedDefaults(full bool) error {
	group := defaultGroupID()
	if group >= 0 {
		return nil
	}
	var pending []struct{ UserID, Revision int64 }
	if err := storage.DB.Raw("SELECT user_id,revision FROM title_default_queue ORDER BY user_id LIMIT 500").Scan(&pending).Error; err != nil {
		return err
	}
	invalidated := len(pending) > 0 && pending[0].UserID == 0
	if full || invalidated {
		if err := RefreshDefaults(); err != nil {
			return err
		}
		if invalidated {
			if err := storage.DB.Exec("DELETE FROM title_default_queue WHERE user_id=0 AND revision=?", pending[0].Revision).Error; err != nil {
				return err
			}
			pending = pending[1:]
		}
	}
	// Re-read each user under the same write lock as the dequeue.
	for len(pending) > 0 {
		n := min(100, len(pending))
		ids := make([]int64, n)
		for i, r := range pending[:n] {
			ids[i] = r.UserID
		}
		if err := Transaction(func(tx *gorm.DB) error {
			if err := TrackGroupInTx(tx, group, ""); err != nil {
				return err
			}
			if err := applyDefaultChanges(tx, group, ids); err != nil {
				return err
			}
			return tx.Exec("DELETE FROM title_default_queue WHERE user_id IN ?", ids).Error
		}); err != nil {
			return err
		}
		pending = pending[n:]
	}
	return nil
}
