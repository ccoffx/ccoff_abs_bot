package joinverify

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/telegram"
)

func decodeEvent(payload string) (tgbotapi.ChatMemberUpdated, bool) {
	var e tgbotapi.ChatMemberUpdated
	if err := json.Unmarshal([]byte(payload), &e); err != nil {
		return e, false
	}
	return e, telegram.ValidMemberChange(&e)
}

// ErrRepairConflict leaves the corrected database record quarantined. The
// inbox must preserve the other copy separately instead of retrying forever.
var ErrRepairConflict = errors.New("隔离事件与重新投递的事件不一致")

// INSERT acquires the SQLite writer lock before checking a duplicate. A
// correction can repair damaged data or confirm a matching manual edit.
// Never re-open a completed valid event or overwrite an in-flight event.
func (s *Service) storeEvent(row model.JoinVerificationEvent, valid bool) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if res.Error != nil || res.RowsAffected != 0 || !valid {
			return res.Error
		}
		var old model.JoinVerificationEvent
		if err := tx.Where("update_id = ?", row.UpdateID).First(&old).Error; err != nil {
			return err
		}
		if stored, ok := decodeEvent(old.Payload); ok {
			if old.Done || old.QuarantinedAt == nil {
				return nil
			}
			incoming, ok := decodeEvent(row.Payload)
			if !ok || !reflect.DeepEqual(stored, incoming) {
				return fmt.Errorf("%w: update_id=%d", ErrRepairConflict, row.UpdateID)
			}
		}
		return tx.Model(&model.JoinVerificationEvent{}).Where("update_id = ?", row.UpdateID).Updates(map[string]any{
			"payload": row.Payload, "original_payload": gorm.Expr("COALESCE(original_payload, payload, '')"), "created_at": row.CreatedAt,
			"done": false, "quarantined_at": nil,
		}).Error
	})
}

// A concurrent repair must win over the worker's stale invalid snapshot.
func (s *Service) quarantineEvent(row model.JoinVerificationEvent) error {
	res := s.db.Model(&model.JoinVerificationEvent{}).
		Where("update_id = ? AND COALESCE(CAST(payload AS TEXT),'') = ? AND quarantined_at IS NULL", row.UpdateID, row.Payload).
		Updates(map[string]any{"quarantined_at": s.now(), "done": false, "original_payload": gorm.Expr("COALESCE(original_payload, payload, '')")})
	if res.Error == nil && res.RowsAffected > 0 {
		log.Printf("已隔离入群验证异常事件: update_id=%d", row.UpdateID)
	}
	return res.Error
}

// Legacy releases marked malformed rows done. Validate a bounded batch
// before pruning so upgrading cannot silently delete those originals.
func (s *Service) cleanupEvents() error {
	cutoff := s.now().Add(-48 * time.Hour)
	const expired = "done = ? AND quarantined_at IS NULL AND created_at < ?"
	var rows []model.JoinVerificationEvent
	if err := s.db.Select("update_id", "payload").Where(expired, true, cutoff).Limit(100).Find(&rows).Error; err != nil {
		return err
	}
	var ids []int
	for _, row := range rows {
		if _, ok := decodeEvent(row.Payload); !ok {
			if err := s.quarantineEvent(row); err != nil {
				return err
			}
			continue
		}
		ids = append(ids, row.UpdateID)
	}
	if len(ids) == 0 {
		return nil
	}
	return s.db.Where(expired, true, cutoff).Where("update_id IN ?", ids).Delete(&model.JoinVerificationEvent{}).Error
}

var errSuperseded = errors.New("repaired member event superseded")

// Repairs may arrive after newer events were processed. Compare only events
// for this chat and member. Telegram timestamps have one-second resolution.
func (s *Service) checkRepair(updateID int, e tgbotapi.ChatMemberUpdated, r model.JoinVerification) error {
	if e.Chat.ID != s.groupID && e.Chat.ID != s.channelID {
		return errSuperseded
	}
	if e.Date > 0 && !r.StartedAt.IsZero() && int64(e.Date) < r.StartedAt.Unix() {
		return errSuperseded
	}
	// Re-following does not replace the private confirmation revoked by a
	// departure. Persist revocation before any fallible membership query.
	if e.Chat.ID == s.channelID && sdkPresent(e.OldChatMember) && !sdkPresent(e.NewChatMember) && active(r.State) && (r.Confirmed || updateID > r.RevokedThroughID) {
		if updateID > 0 && updateID < r.ConfirmedUpdateID {
			return errSuperseded
		}
		return nil
	}
	// A later moderator intervention ends an existing round. Do not
	// re-open it by replaying the join that preceded that intervention.
	ignoreEdits := e.Chat.ID == s.groupID && !sdkPresent(e.OldChatMember) &&
		sdkPresent(e.NewChatMember) && r.State != "manual"
	newer, err := s.hasSupersedingEvent(updateID, e, ignoreEdits, false)
	if err != nil {
		return err
	}
	if newer {
		return errSuperseded
	}
	id := e.NewChatMember.User.ID
	// A genuine leave can end a failed kick even if the user is already
	// back. checkRemovalEvent owns that lookup. Repaired moderator bans
	// still need to be checked against the current membership below.
	if e.Chat.ID == s.groupID && (r.State == "kicking" || r.State == "unbanning") && e.NewChatMember.Status != "kicked" {
		return nil
	}
	if !sdkPresent(e.NewChatMember) {
		current, err := s.getMember(e.Chat.ID, id)
		if err != nil {
			return err
		}
		if current.present() {
			return errSuperseded
		}
		if current.Status != "left" && current.Status != "kicked" && current.Status != "restricted" {
			return fmt.Errorf("unknown Telegram membership status")
		}
	}
	return nil
}

// For a recovered join, a role change alone does not establish that
// membership verification ran. Use the same restricted.is_member rule as
// the live handler when distinguishing edits from membership transitions.
func (s *Service) hasSupersedingEvent(updateID int, e tgbotapi.ChatMemberUpdated, ignoreEdits, includePending bool) (bool, error) {
	query := s.db.Model(&model.JoinVerificationEvent{}).Select("payload").
		Where("update_id > ? AND quarantined_at IS NULL", updateID)
	if !includePending {
		query = query.Where("done = ?", true)
	}
	rows, err := query.
		Where(`CASE WHEN json_valid(payload) THEN
 json_extract(payload,'$.chat.id') = ? AND json_extract(payload,'$.new_chat_member.user.id') = ?
 AND COALESCE(json_extract(payload,'$.date'),0) >= ? ELSE 0 END`, e.Chat.ID, e.NewChatMember.User.ID, e.Date).Rows()
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return false, err
		}
		newer, ok := decodeEvent(payload)
		if ok && (!ignoreEdits || sdkPresent(newer.OldChatMember) != sdkPresent(newer.NewChatMember)) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// A timer cannot establish that the queue has caught up. Check beyond
// the current sweep's batch before retrying a destructive action.
func (s *Service) pendingGroupEvent(userID int64) (bool, error) {
	var found int
	err := s.db.Model(&model.JoinVerificationEvent{}).Select("1").
		Where("done = ? AND quarantined_at IS NULL", false).
		Where(`CASE WHEN json_valid(payload) THEN
 json_extract(payload,'$.chat.id') = ? AND json_extract(payload,'$.new_chat_member.user.id') = ?
 ELSE 0 END`, s.groupID, userID).Limit(1).Scan(&found).Error
	return found == 1, err
}

// A live snapshot cannot distinguish our mute from a later moderator
// mute, or continuous subscription from a departure followed by a return.
// Defer to queued group changes and channel departures after confirmation.
func (s *Service) pendingRestoreEvent(tx *gorm.DB, r *model.JoinVerification) (bool, error) {
	rows, err := tx.Model(&model.JoinVerificationEvent{}).Select("payload").
		Where("done = ? AND quarantined_at IS NULL", false).
		Where(`CASE WHEN json_valid(payload) THEN
 json_extract(payload,'$.new_chat_member.user.id') = ? AND
 (json_extract(payload,'$.chat.id') = ? OR
 (json_extract(payload,'$.chat.id') = ? AND update_id > ?))
 ELSE 0 END`, r.UserID, s.groupID, s.channelID, r.ConfirmedUpdateID).Rows()
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return false, err
		}
		e, ok := decodeEvent(payload)
		if ok && (e.Chat.ID == s.groupID || (sdkPresent(e.OldChatMember) && !sdkPresent(e.NewChatMember))) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Compare the join snapshot with the live restriction before attributing
// it to a moderator. The SDK exposes only a single legacy media flag.
// If granular media or topic rights cannot be verified, keep them intact.
func sameJoinRestriction(join tgbotapi.ChatMember, live member) bool {
	if join.Status != "restricted" || live.Status != "restricted" || join.UntilDate != live.UntilDate {
		return false
	}
	return live.permissions == (permissions{
		SendMessages: join.CanSendMessages, SendPolls: join.CanSendPolls,
		SendOtherMessages: join.CanSendOtherMessages, AddWebPagePreviews: join.CanAddWebPagePreviews,
		ChangeInfo: join.CanChangeInfo, InviteUsers: join.CanInviteUsers, PinMessages: join.CanPinMessages,
		SendAudios: join.CanSendMediaMessages, SendDocuments: join.CanSendMediaMessages,
		SendPhotos: join.CanSendMediaMessages, SendVideos: join.CanSendMediaMessages,
		SendVideoNotes: join.CanSendMediaMessages, SendVoiceNotes: join.CanSendMediaMessages,
	})
}

// checkRemovalEvent runs under the user lock. Returning errSuperseded keeps
// the pending kick/unban for advance; a lookup error retries the event first.
func (s *Service) checkRemovalEvent(updateID int, e tgbotapi.ChatMemberUpdated, r *model.JoinVerification) error {
	if e.NewChatMember.Status == "kicked" {
		// Enqueue filters our own actions. An explicit moderator ban wins.
		return nil
	}
	was, present := sdkPresent(e.OldChatMember), sdkPresent(e.NewChatMember)
	if !present && (!was || r.State == "unbanning") {
		// A nonmember status change or delayed leave cannot settle an unban.
		return errSuperseded
	}
	if e.Date > 0 && int64(e.Date) < r.StartedAt.Unix() {
		return errSuperseded
	}
	early := int64(e.Date) < r.Deadline.Unix()
	if r.State != "unbanning" {
		// Keep evidence from this round across sweeps. A leave stamped
		// in the starting second may belong to the previous membership.
		if early && !present && int64(e.Date) > r.StartedAt.Unix() && updateID > r.RetryLeaveID {
			if r.RetryLeaveID == 0 {
				r.RetryLeaveUntil = s.now().Add(5 * time.Second)
			}
			r.RetryLeaveID, r.RetryLeaveDate = updateID, e.Date
			if err := s.save(r); err != nil {
				return err
			}
		}
		afterLeave := r.RetryLeaveID > 0 && updateID > r.RetryLeaveID && e.Date >= r.RetryLeaveDate
		if early && !afterLeave {
			return errSuperseded
		}
		if afterLeave && !was && present {
			// Defer to a later moderator edit or departure even when it
			// is queued behind this join. Never re-mute ahead of the edit.
			newer, err := s.hasSupersedingEvent(updateID, e, false, true)
			if err != nil {
				return err
			}
			if newer {
				return errSuperseded
			}
		}
	} else if early && was {
		// After a confirmed ban, live presence can prove a rejoin
		// despite clock skew, but a role edit cannot.
		return errSuperseded
	}
	current, err := s.getMember(s.groupID, r.UserID)
	if err != nil {
		return err
	}
	if current.Status == "kicked" {
		// Our ban may have succeeded even when the HTTP response was lost.
		return errSuperseded
	}
	if !current.present() && current.Status != "left" && current.Status != "restricted" {
		return fmt.Errorf("unknown Telegram membership status")
	}
	if !present {
		// A real leave ends a failed kick. The join may arrive in a later
		// polling batch, with the member already back under the old mute.
		return nil
	}
	if !current.present() {
		return errSuperseded
	}
	// Preserve restrictions changed after the join, even if the edit
	// update is still in transit. Matching originals are saved by ensure.
	changed := current.Status == "restricted" && (current.permissions != (permissions{}) || current.UntilDate != 0) &&
		!sameJoinRestriction(e.NewChatMember, current)
	lifted := e.NewChatMember.Status == "restricted" && current.Status == "member"
	if !was && (changed || lifted) {
		if err := s.manual(r, "restrictions changed after rejoin; manual review required"); err != nil {
			return err
		}
		return errSuperseded
	}
	return nil
}
