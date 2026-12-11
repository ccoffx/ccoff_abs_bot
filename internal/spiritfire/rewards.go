package spiritfire

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func PrepareEvent(tx *gorm.DB, key string, now time.Time, chatID ...int64) error {
	if err := Lock(tx); err != nil {
		return err
	}
	if now.IsZero() {
		now = time.Now()
	}
	r, err := RulesAt(tx, Day(now))
	if err != nil {
		return err
	}
	event := model.SpiritFireEvent{ID: key, RulesJSON: Encode(r)}
	if len(chatID) > 0 {
		event.ChatID = chatID[0]
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&event).Error
}

type AwardResult struct {
	FireID      uint
	OwnerID     int64
	ScrollUsers []int64
}

const fireAnnouncementPrefix = "🔥 异火出世！道友 "

func fireAnnouncementOwnerPrefix(owner int64) string {
	return fmt.Sprintf("%s%d 通过", fireAnnouncementPrefix, owner)
}

// RebindUnsentAnnouncementOwner also updates in-flight notices in case Telegram
// rejects the current send and the outbox returns them to the pending queue.
func RebindUnsentAnnouncementOwner(tx *gorm.DB, oldID, newID int64) error {
	oldPrefix := fireAnnouncementOwnerPrefix(oldID)
	newPrefix := fireAnnouncementOwnerPrefix(newID)
	return tx.Model(&model.SpiritFireNotice{}).
		Where("status IN ? AND text LIKE ?", []string{"pending", "sending"}, oldPrefix+"%").
		UpdateColumn("text", gorm.Expr("? || substr(text, length(?) + 1)", newPrefix, oldPrefix)).Error
}

// RenderNoticeText resolves the player when the outbox sends the announcement.
// Older queued announcements use the same format, while private notices are already complete.
func RenderNoticeText(db *gorm.DB, text string) string {
	payload, ok := strings.CutPrefix(text, fireAnnouncementPrefix)
	if !ok {
		return text
	}
	id, detail, found := strings.Cut(payload, " 通过")
	owner, err := strconv.ParseInt(id, 10, 64)
	if !found || err != nil || owner <= 0 {
		return text
	}
	name := textfmt.TelegramNameText(storage.GroupNameIn(db, owner, ""), textfmt.TelegramNameMaxUTF16)
	return "🔥 异火出世！" + textfmt.Copyable(name) + "通过" + detail
}

func queueFireAnnouncement(tx *gorm.DB, owner int64, fireName, source string, activityChatID int64) error {
	var notices []model.SpiritFireNotice
	text := fmt.Sprintf("%s%s获得全服唯一的【%s】。发送“异火榜”查看归属。", fireAnnouncementOwnerPrefix(owner), source, fireName)
	if activityChatID != 0 {
		notices = append(notices, model.SpiritFireNotice{UserID: activityChatID, Text: text})
	}
	if cfg := config.AppConfig; cfg != nil && cfg.NoticeGroupID != 0 && cfg.NoticeGroupID != activityChatID {
		notices = append(notices, model.SpiritFireNotice{UserID: cfg.NoticeGroupID, Text: text})
	}
	if len(notices) == 0 {
		return nil
	}
	return tx.Create(&notices).Error
}

// Activity callers supply only participants meeting their original effective
// contribution threshold. One lottery per event, all candidates equally likely.
func AwardInTx(tx *gorm.DB, key string, candidates []int64, boss bool, now time.Time) error {
	if err := Lock(tx); err != nil {
		return err
	}
	var event model.SpiritFireEvent
	err := tx.First(&event, "id = ?", key).Error

	if err != nil {
		return err
	}
	if event.Settled {
		return nil
	}
	rules, err := ParseRules(event.RulesJSON)
	if err != nil {
		return err
	}
	ids := []int64{}
	seen := map[int64]bool{}
	for _, id := range candidates {
		if seen[id] {
			continue
		}
		seen[id] = true
		ok, err := Eligible(tx, id, now)
		if err != nil {
			return err
		}
		if ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	result := AwardResult{}
	chance := rules.RealmChance
	source := "高阶宗门秘境"
	if boss {
		chance = rules.BossChance
		source = "击败世界 Boss"
	}
	if len(ids) > 0 {
		fireRoll, err := security.RandomIntRange(1, 100)
		if err != nil {
			return err
		}
		if fireRoll <= chance {
			var free []model.SpiritFire
			if err := tx.Where("owner_id = 0 AND rank > 1").Order("id").Find(&free).Error; err != nil {
				return err
			}
			if len(free) > 0 {
				fireIndex, err := security.RandomIntRange(0, len(free)-1)
				if err != nil {
					return err
				}
				ownerIndex, err := security.RandomIntRange(0, len(ids)-1)
				if err != nil {
					return err
				}
				f := free[fireIndex]
				owner := ids[ownerIndex]
				res := tx.Model(&model.SpiritFire{}).Where("id = ? AND owner_id = 0", f.ID).Updates(map[string]any{"owner_id": owner, "acquired_at": now, "grace_at": nil})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected != 1 {
					return ErrChanged
				}
				result.FireID = f.ID
				result.OwnerID = owner
				if err := MarkHoldings(tx, owner, now); err != nil {
					return err
				}
				if err := queueFireAnnouncement(tx, owner, f.Name, source, event.ChatID); err != nil {
					return err
				}
				if err := tx.Create(&model.SpiritFireNotice{UserID: owner, Text: fmt.Sprintf("🔥 异火出世！你获得了全服唯一的【%s】。私聊发送“我的异火”查看并选择启用。", f.Name)}).Error; err != nil {
					return err
				}
			}
		}
	}
	for _, id := range ids {
		scrollRoll, err := security.RandomIntRange(1, 100)
		if err != nil {
			return err
		}
		if scrollRoll > rules.ScrollChance {
			continue
		}
		w := model.SpiritFireWallet{UserID: id, Scrolls: 1}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoUpdates: clause.Assignments(map[string]any{"scrolls": gorm.Expr("scrolls + 1")})}).Create(&w).Error; err != nil {
			return err
		}
		result.ScrollUsers = append(result.ScrollUsers, id)
		if err := tx.Create(&model.SpiritFireNotice{UserID: id, Text: "📜 活动机缘：获得焚诀古卷 ×1，已存入焚诀档案。"}).Error; err != nil {
			return err
		}
	}
	if err := tx.Model(&event).Updates(map[string]any{"settled": true, "result_json": Encode(result)}).Error; err != nil {
		return err
	}
	return Audit(tx, 0, "ACTIVITY", result.FireID, key+" "+Encode(result))
}
