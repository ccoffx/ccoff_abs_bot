package titles

import (
	"log"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/realm"
	"ccoff-abs-bot/internal/storage"
)

type defaultTitleRow struct {
	UserID                                                int64
	Bound, Member, Equipped                               bool
	Major, Minor                                          int
	MajorName, TitleName, MinorName, TitleKey, DesiredTag string
}

// Read only the columns that determine the displayed tag. Include orphaned
// equipment so unbinding also clears a previously published Telegram tag.
func defaultTitleChanges(db *gorm.DB, group int64, ids []int64) ([]defaultTitleRow, error) {
	source := `SELECT telegram_id AS uid FROM users WHERE deleted_at IS NULL AND telegram_id>0 AND abs_user_id<>'' AND status IS NOT 'unbound'
 UNION SELECT user_id FROM title_equipments WHERE chat_id=?`
	args := []any{group}
	if ids != nil {
		source = "SELECT telegram_id AS uid FROM users WHERE telegram_id IN ? UNION SELECT user_id FROM title_equipments WHERE chat_id=? AND user_id IN ?"
		args = []any{ids, group, ids}
	}
	args = append(args, group, group)
	var rows []defaultTitleRow
	err := db.Raw(`SELECT x.uid user_id, (u.id IS NOT NULL AND trim(u.abs_user_id)<>'' AND u.status IS NOT 'unbound') bound,
 m.user_id IS NOT NULL member,e.user_id IS NOT NULL equipped,e.title_key,e.desired_tag,
 coalesce(c.major_realm,0) major,coalesce(c.minor_realm,1) minor,
 a.name major_name,a.title_name,b.name minor_name
 FROM (`+source+`) x
 LEFT JOIN users u ON u.telegram_id=x.uid AND u.deleted_at IS NULL
 LEFT JOIN cultivations c ON c.user_id=x.uid
 LEFT JOIN cultivation_realm_configs a ON a.major_realm=coalesce(c.major_realm,0) AND a.enabled=1 AND a.deleted_at IS NULL
 LEFT JOIN cultivation_minor_realm_configs b ON b.major_realm=coalesce(c.major_realm,0) AND b.minor_realm=coalesce(c.minor_realm,1) AND b.enabled=1 AND b.deleted_at IS NULL
 LEFT JOIN title_members m ON m.user_id=x.uid AND m.chat_id=?
 LEFT JOIN title_equipments e ON e.user_id=x.uid AND e.chat_id=?`, args...).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	changes := rows[:0]
	for _, r := range rows {
		if !r.Bound && !r.Equipped {
			continue
		}
		if d, ok := ByKey(r.TitleKey); ok && d.Unique {
			held, err := heldInTx(db, group, r.UserID, d)
			if err != nil {
				return nil, err
			}
			if held {
				if r.Bound && !r.Member {
					changes = append(changes, r)
				}
				continue
			}
		}
		tag := ""
		if r.Bound {
			if realm.StageCount(r.Major) == 0 {
				// Preserve the last good tag. A corrected realm enqueues the user
				// again, and hourly reconciliation also retries the record.
				log.Printf("跳过无效称号境界 user=%d major=%d", r.UserID, r.Major)
				continue
			}
			name := strings.TrimSpace(r.TitleName)
			if name == "" {
				name = r.MajorName
			}
			tag = realm.Format(r.Major, r.Minor, name, r.MinorName)
		}
		if r.Bound && !r.Member || r.TitleKey != RealmKey || r.DesiredTag != tag {
			r.DesiredTag = tag
			r.TitleKey = RealmKey
			changes = append(changes, r)
		}
	}
	return changes, nil
}

func RefreshDefaults() error {
	group := defaultGroupID()
	if group >= 0 {
		return nil
	}
	changes, err := defaultTitleChanges(storage.DB, group, nil)
	if err != nil {
		return err
	}
	for len(changes) > 0 {
		n := min(100, len(changes))
		ids := make([]int64, n)
		for i, r := range changes[:n] {
			ids[i] = r.UserID
		}
		// Recheck current ownership under the write lock. A concurrent equip,
		// promotion or unbind must win over the earlier read-only snapshot.
		err = Transaction(func(tx *gorm.DB) error {
			if err := TrackGroupInTx(tx, group, ""); err != nil {
				return err
			}
			return applyDefaultChanges(tx, group, ids)
		})
		if err != nil {
			return err
		}
		changes = changes[n:]
	}
	return nil
}

func applyDefaultChanges(tx *gorm.DB, group int64, ids []int64) error {
	rows, err := defaultTitleChanges(tx, group, ids)
	if err != nil {
		return err
	}
	var members []model.TitleMember
	var equipment []model.TitleEquipment
	for _, r := range rows {
		if r.Bound && !r.Member {
			members = append(members, model.TitleMember{ChatID: group, UserID: r.UserID})
		}
		if r.TitleKey == RealmKey {
			equipment = append(equipment, model.TitleEquipment{ChatID: group, UserID: r.UserID, TitleKey: RealmKey, DesiredTag: r.DesiredTag, Version: 1, SyncHint: "等待后台同步群标签或管理员头衔"})
		}
	}
	if len(members) > 0 {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&members).Error; err != nil {
			return err
		}
	}
	if len(equipment) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "chat_id"}, {Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{"title_key": RealmKey, "desired_tag": gorm.Expr("excluded.desired_tag"), "version": gorm.Expr("version+1"), "next_sync_at": time.Time{}, "sync_hint": gorm.Expr("excluded.sync_hint")}),
		Where:     clause.Where{Exprs: []clause.Expression{gorm.Expr("title_key IS NOT excluded.title_key OR desired_tag IS NOT excluded.desired_tag")}},
	}).Create(&equipment).Error
}
