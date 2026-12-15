package game

import (
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func createWorldBossEventRecord(db *gorm.DB, event *model.WorldBossEvent) error {
	if db == nil || event == nil {
		return fmt.Errorf("WORLD_BOSS_EVENT_INVALID")
	}
	event.BossID = textfmt.FormatPlainValue(event.BossID)
	event.Name = textfmt.FormatPlainValue(event.Name)
	event.Status = textfmt.FormatPlainValue(event.Status)
	return db.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.PrepareEvent(tx, "boss:"+event.BossID, event.StartAt, event.ChatID); err != nil {
			return err
		}
		res := tx.Create(event)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("WORLD_BOSS_EVENT_CREATE_MISSED")
		}
		return nil
	})
}

func createWorldBossParticipantInTx(db *gorm.DB, participant *model.WorldBossParticipant) (bool, error) {
	if db == nil || participant == nil {
		return false, fmt.Errorf("WORLD_BOSS_PARTICIPANT_INVALID")
	}
	entry := *participant
	entry.BossID = textfmt.FormatPlainValue(entry.BossID)
	entry.UserName = textfmt.FormatPlainValue(entry.UserName)
	res := db.Clauses(clause.OnConflict{
		DoNothing: true,
	}).Create(&entry)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	*participant = entry
	return true, nil
}

const (
	worldBossName      = "域外心魔"
	worldBossStartHour = 21
	worldBossEndHour   = 22

	worldBossBaseHP           = 100
	worldBossMinHP            = 120
	worldBossMaxHP            = 450
	worldBossHPPerParticipant = 12

	worldBossActualDamagePerHour      = 30.0
	worldBossValidDamage              = 3.0
	worldBossCultivationBonusPerStage = 0.01
	worldBossCultivationBonusCap      = 0.25
	worldBossJoinCloseBeforeEnd       = 15 * time.Minute
	worldBossSettlementStaleAfter     = 30 * time.Minute
	worldBossRedPacketPointsPerPerson = 3
)

func worldBossPointDescriptionName(name string) string {
	return textfmt.LotteryDisplayText(name, 80, "-")
}

var (
	worldBossRankOrder = "damage DESC, delta_hours DESC, created_at ASC"
	// worldBossLiveRefreshMu serializes scheduled damage refreshes and payouts.
	// Foreground queries never acquire it or perform remote synchronization.
	worldBossLiveRefreshMu sync.Mutex
)

func isWorldBossOpenDay(weekday time.Weekday) bool {
	return weekday == time.Saturday || weekday == time.Sunday
}

func worldBossShouldStartAt(local time.Time) bool {
	if !isWorldBossOpenDay(local.Weekday()) {
		return false
	}
	start := time.Date(local.Year(), local.Month(), local.Day(), worldBossStartHour, 0, 0, 0, local.Location())
	end := time.Date(local.Year(), local.Month(), local.Day(), worldBossEndHour, 0, 0, 0, local.Location())
	return !local.Before(start) && local.Before(end.Add(-worldBossJoinCloseBeforeEnd))
}

func StartWorldBossScheduler(bot *tgbotapi.BotAPI) {
	go func() {
		ticker := time.NewTicker(activitySchedulerInterval)
		defer ticker.Stop()

		runWorldBossSchedulerTick(bot, time.Now())
		for now := range ticker.C {
			runWorldBossSchedulerTick(bot, now)
		}
	}()

	log.Println("✅ 世界Boss调度器已启动：每周六、周日 21:00-22:00")
}

func runWorldBossSchedulerTick(bot *tgbotapi.BotAPI, now time.Time) {
	if config.AppConfig == nil || config.AppConfig.NoticeGroupID == 0 {
		return
	}
	local := now.In(time.FixedZone("CST", 8*3600))
	if worldBossShouldStartAt(local) {
		// The persisted Boss ID prevents duplicate starts. Keep checking during
		// the join window so a restart or transient database failure can recover.
		go startWorldBossEvent(bot, config.AppConfig.NoticeGroupID, local)
	}
	go refreshActiveWorldBosses(bot, local)
	go settleExpiredWorldBosses(bot, local)
}

func HandleWorldBossCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.From == nil {
		return false
	}

	text = strings.TrimSpace(text)
	if text != "世界Boss" && text != "Boss状态" && text != "参加Boss" && text != "Boss排行" && text != "Boss明细" {
		return false
	}

	telegram.RegisterIncomingGroupCommandForAutoDelete(msg)

	switch text {
	case "世界Boss", "Boss状态":
		handleWorldBossStatus(bot, msg)
	case "参加Boss":
		handleJoinWorldBoss(bot, msg)
	case "Boss排行":
		handleWorldBossRank(bot, msg)
	case "Boss明细":
		handleWorldBossDetail(bot, msg)
	}

	return true
}

func startWorldBossEvent(bot *tgbotapi.BotAPI, chatID int64, now time.Time) {
	startAt := time.Date(now.Year(), now.Month(), now.Day(), worldBossStartHour, 0, 0, 0, now.Location())
	endAt := time.Date(now.Year(), now.Month(), now.Day(), worldBossEndHour, 0, 0, 0, now.Location())
	bossID := "WB-" + startAt.Format("20060102")

	exists, err := worldBossEventExists(bossID)
	if err != nil {
		log.Printf("❌ 查询世界Boss是否已存在失败: boss=%s err=%s", textfmt.FormatPlainValue(bossID), textfmt.FormatPlainError(err))
		return
	}
	if exists {
		return
	}

	maxHP := calculateWorldBossMaxHP(0)

	event := model.WorldBossEvent{
		BossID:    bossID,
		Name:      worldBossName,
		ChatID:    chatID,
		Status:    "active",
		StartAt:   startAt,
		EndAt:     endAt,
		MaxHP:     maxHP,
		CurrentHP: float64(maxHP),
	}

	if err := createWorldBossEventRecord(storage.DB, &event); err != nil {
		log.Printf("❌ 创建世界Boss失败: %s", textfmt.FormatPlainError(err))
		return
	}

	notice := fmt.Sprintf(
		"🌑 **【世界Boss降临】** 🌑\n\n"+
			"域外心魔撕裂天幕，诸位道友请共同听书镇压！\n\n"+
			"Boss：**%s**\n"+
			"时间：`21:00 - 22:00`\n"+
			"血量：`%.2f/%d`（基础 `%d` + 每名参与者 `%d`，最低 `%d`，最高 `%d`）\n\n"+
			"发送 `参加Boss` 记录当前实际听书时长。\n"+
			"最后 `%d` 分钟停止新道友加入。\n"+
			"结算伤害 = 参与后 Boss 时段实际听书小时 × `%.0f` ×（1 + 修为加成 + 宗门科技）。\n"+
			"修为加成：按小境界进度递增，每个完整大境界 `+4%%`，最高 `+25%%`。\n"+
			"击杀后积分、贡献、声望按有效伤害占比分配；红包按有效人数每人 1 份、总额每人 3 积分生成。\n\n"+
			"发送 `Boss状态` 查看进度，`Boss排行` 查看伤害榜，`Boss明细` 查看本人战况。",
		textfmt.EscapeMarkdown(event.Name),
		event.CurrentHP,
		event.MaxHP,
		worldBossBaseHP,
		worldBossHPPerParticipant,
		worldBossMinHP,
		worldBossMaxHP,
		int(worldBossJoinCloseBeforeEnd.Minutes()),
		worldBossActualDamagePerHour,
	)

	telegram.SendGroupAutoDeleteMessage(bot, chatID, notice)
	ensureWorldBossLiveBoard(bot, event)
}

func worldBossEventExists(bossID string) (bool, error) {
	bossID = strings.TrimSpace(bossID)
	if bossID == "" {
		return false, fmt.Errorf("INVALID_WORLD_BOSS_ID")
	}
	var existing model.WorldBossEvent
	if err := storage.DB.Where("boss_id = ?", bossID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func calculateWorldBossMaxHP(participantCount int) int {
	if participantCount < 0 {
		participantCount = 0
	}

	maxHP := worldBossBaseHP + participantCount*worldBossHPPerParticipant
	if maxHP < worldBossMinHP {
		maxHP = worldBossMinHP
	}
	if maxHP > worldBossMaxHP {
		maxHP = worldBossMaxHP
	}
	return maxHP
}

func worldBossJoinDeadline(event model.WorldBossEvent) time.Time {
	return event.EndAt.Add(-worldBossJoinCloseBeforeEnd)
}

func canJoinWorldBossAt(event model.WorldBossEvent, now time.Time) bool {
	if event.BossID == "" || event.Status != "active" || event.IsKilled || event.ListeningCutoffAt != nil {
		return false
	}
	if now.Before(event.StartAt) || !now.Before(event.EndAt) {
		return false
	}
	return now.Before(worldBossJoinDeadline(event))
}

func refreshWorldBossStoredHPByParticipants(bossID string) (event model.WorldBossEvent, err error) {
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		event, err = refreshWorldBossStoredHPByParticipantsInTx(tx, bossID)
		return err
	})
	return event, err
}

func refreshWorldBossStoredHPByParticipantsInTx(tx *gorm.DB, bossID string) (event model.WorldBossEvent, err error) {
	err = func() error {
		// Serialize the local join/HP update with background publication, without
		// waiting for the refresh mutex or holding a transaction across ABS calls.
		lock := tx.Model(&model.WorldBossEvent{}).Where("boss_id = ? AND status = ?", bossID, "active").UpdateColumn("status", "active")
		if lock.Error != nil {
			return lock.Error
		}
		if lock.RowsAffected != 1 {
			return fmt.Errorf("WORLD_BOSS_ACTIVE_STATE_CHANGED")
		}
		if err := tx.Where("boss_id = ? AND status = ?", bossID, "active").First(&event).Error; err != nil {
			return err
		}

		if event.IsKilled || event.ListeningCutoffAt != nil {
			return nil
		}

		var participantCount int64
		if err := tx.Model(&model.WorldBossParticipant{}).
			Where("boss_id = ?", bossID).
			Count(&participantCount).Error; err != nil {
			return err
		}

		var totalDamage float64
		if err := tx.Model(&model.WorldBossParticipant{}).
			Where("boss_id = ?", bossID).
			Select("COALESCE(SUM(damage), 0)").
			Scan(&totalDamage).Error; err != nil {
			return err
		}
		totalDamage = roundWorldBossDamage(totalDamage)

		maxHP := calculateWorldBossMaxHP(int(participantCount))
		currentHP := float64(maxHP) - totalDamage
		if currentHP < 0 {
			currentHP = 0
		} else {
			currentHP = roundWorldBossDamage(currentHP)
		}
		isKilled := totalDamage >= float64(maxHP)
		if isKilled {
			cutoff := minTime(time.Now(), event.EndAt)
			event.ListeningCutoffAt = &cutoff
		}

		res := tx.Model(&model.WorldBossEvent{}).
			Where("boss_id = ? AND status = ?", bossID, "active").
			Updates(map[string]interface{}{
				"max_hp":              maxHP,
				"current_hp":          currentHP,
				"is_killed":           isKilled,
				"listening_cutoff_at": event.ListeningCutoffAt,
				"participant_count":   int(participantCount),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("WORLD_BOSS_ACTIVE_STATE_CHANGED")
		}

		event.MaxHP = maxHP
		event.CurrentHP = currentHP
		event.IsKilled = isKilled
		event.ParticipantCount = int(participantCount)
		return nil
	}()
	return event, err
}

func settleExpiredWorldBosses(bot *tgbotapi.BotAPI, now time.Time) {
	recoverStaleWorldBossSettlements(now)

	var events []model.WorldBossEvent
	if err := storage.DB.Where("status IN ? AND (end_at <= ? OR listening_cutoff_at IS NOT NULL OR is_killed = ?)", []string{"active", "settling"}, now, true).Find(&events).Error; err != nil {
		log.Printf("⚠️ 查询到期世界Boss失败，已跳过本轮结算扫描: now=%s err=%s", textfmt.FormatPlainValue(now.Format(time.RFC3339)), textfmt.FormatPlainError(err))
		return
	}

	runActivityEventBatch(len(events), func(i int) { settleWorldBoss(bot, events[i].BossID) })
}

func refreshActiveWorldBosses(bot *tgbotapi.BotAPI, now time.Time) {
	recoverStaleWorldBossSettlements(now)

	var events []model.WorldBossEvent
	if err := storage.DB.Where("status = ? AND start_at <= ? AND end_at > ?", "active", now, now).Find(&events).Error; err != nil {
		log.Printf("⚠️ 查询进行中世界Boss失败，已跳过本轮实时刷新: now=%s err=%s", textfmt.FormatPlainValue(now.Format(time.RFC3339)), textfmt.FormatPlainError(err))
		return
	}

	for _, event := range events {
		if event.IsKilled || event.ListeningCutoffAt != nil {
			settleWorldBoss(bot, event.BossID)
			continue
		}
		if !worldBossLiveRefreshDue(event, now) {
			continue
		}
		refreshed, ran, err := tryRefreshWorldBossLiveDamage(event)
		if err != nil {
			log.Printf("⚠️ 世界Boss实时伤害刷新失败: boss=%s err=%s", textfmt.FormatPlainValue(event.BossID), textfmt.FormatPlainError(err))
			continue
		}
		if !ran {
			continue
		}
		if refreshed.IsKilled {
			settleWorldBoss(bot, refreshed.BossID)
			continue
		}
		ensureWorldBossLiveBoard(bot, refreshed)
	}
}

func recoverStaleWorldBossSettlements(now time.Time) {
	if storage.DB == nil {
		return
	}
	cutoff := now.Add(-worldBossSettlementStaleAfter)
	res := storage.DB.Model(&model.WorldBossEvent{}).
		Where("status = ? AND updated_at < ? AND settled_at IS NULL", "settling", cutoff).
		Update("status", "active")
	if res.Error != nil {
		log.Printf("世界Boss settling 恢复扫描失败: cutoff=%s err=%s", textfmt.FormatPlainValue(cutoff.Format(time.RFC3339)), textfmt.FormatPlainError(res.Error))
		return
	}
	if res.RowsAffected > 0 {
		log.Printf("世界Boss settling 已恢复为 active: count=%d cutoff=%s", res.RowsAffected, textfmt.FormatPlainValue(cutoff.Format(time.RFC3339)))
	}
}

// tryRefreshWorldBossLiveDamage 调度器专用：已有刷新在途时直接跳过，等待下一轮 tick，避免重复 ABS 拉取。
// 返回 ran=false 表示本轮未执行，调用方不得基于旧数据刷新战榜或结算。
func tryRefreshWorldBossLiveDamage(event model.WorldBossEvent) (model.WorldBossEvent, bool, error) {
	if !worldBossLiveRefreshMu.TryLock() {
		return event, false, nil
	}
	defer worldBossLiveRefreshMu.Unlock()
	var current model.WorldBossEvent
	if err := storage.DB.Where("boss_id = ?", event.BossID).First(&current).Error; err != nil {
		return event, false, err
	}
	if !worldBossLiveRefreshDue(current, time.Now()) {
		return current, false, nil
	}
	refreshed, _, err := refreshWorldBossLiveDamageLocked(current)
	return refreshed, true, err
}

func refreshWorldBossLiveDamageLocked(event model.WorldBossEvent) (model.WorldBossEvent, float64, error) {
	if event.BossID == "" || event.Status != "active" {
		return event, 0, nil
	}
	var participants []model.WorldBossParticipant
	if err := storage.DB.Where("boss_id = ?", event.BossID).Find(&participants).Error; err != nil {
		return event, 0, err
	}
	refreshAt := time.Now()
	processed := make([]bool, len(participants))
	failures := make([]error, len(participants))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(listeningSyncWorkers-1, len(participants)) {
		workers.Go(func() {
			for i := range jobs {
				processed[i], failures[i] = refreshWorldBossLiveParticipant(&participants[i], event, refreshAt)
			}
		})
	}
	for i := range participants {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	incomplete := false
	for i, err := range failures {
		if err != nil {
			incomplete = true
			log.Printf("世界Boss后台刷新参与者失败: boss=%s user=%d err=%s", textfmt.FormatPlainValue(event.BossID), participants[i].UserID, textfmt.FormatPlainError(err))
		}
	}
	completedAt := time.Now()
	totalDamage := 0.0
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		// Acquire the writer before eligibility reads, without holding it during ABS.
		lock := tx.Model(&model.WorldBossEvent{}).Where("boss_id = ? AND status = ? AND listening_cutoff_at IS NULL", event.BossID, "active").UpdateColumn("status", "active")
		if lock.Error != nil {
			return lock.Error
		}
		if lock.RowsAffected != 1 {
			return fmt.Errorf("WORLD_BOSS_ACTIVE_STATE_CHANGED")
		}
		incomplete = false
		for i := range participants {
			p := participants[i]
			eligible, err := activityLiveParticipantEligible(tx, p.UserID, p.AbsUserID, 0)
			if err != nil {
				return err
			}
			if !eligible {
				if err := clearWorldBossParticipantComputedDamageInTx(tx, p, "eligibility_changed_before_publication"); err != nil {
					return err
				}
				continue
			}
			if failures[i] != nil {
				// A failed account retains its saved damage; healthy accounts still publish.
				incomplete = true
				totalDamage += p.Damage
				continue
			}
			if !processed[i] {
				if err := clearWorldBossParticipantComputedDamageInTx(tx, p, "ineligible_for_live_preview"); err != nil {
					return err
				}
				continue
			}
			res := tx.Model(&model.WorldBossParticipant{}).
				Where("id = ? AND boss_id = ? AND user_id = ?", p.ID, event.BossID, p.UserID).
				Updates(map[string]interface{}{"final_hours": p.FinalHours, "delta_hours": p.DeltaHours,
					"base_damage": p.BaseDamage, "multiplier": p.Multiplier, "damage": p.Damage})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return fmt.Errorf("WORLD_BOSS_PARTICIPANT_DAMAGE_UPDATE_MISSED")
			}
			totalDamage += p.Damage
		}
		totalDamage = roundWorldBossDamage(totalDamage)
		var count int64
		if err := tx.Model(&model.WorldBossParticipant{}).Where("boss_id = ?", event.BossID).Count(&count).Error; err != nil {
			return err
		}
		event.MaxHP = calculateWorldBossMaxHP(int(count))
		event.CurrentHP = math.Max(0, roundWorldBossDamage(float64(event.MaxHP)-totalDamage))
		event.IsKilled = totalDamage >= float64(event.MaxHP)
		event.ParticipantCount = int(count)
		event.LiveRefreshedAt, event.LiveRefreshIncomplete = &completedAt, incomplete
		if inActivityClosingSampleWindow(event.EndAt, refreshAt) {
			event.ClosingSampleStartedAt = &refreshAt
		}
		if event.IsKilled {
			cutoff := minTime(time.Now(), event.EndAt)
			event.ListeningCutoffAt = &cutoff
		}
		res := tx.Model(&model.WorldBossEvent{}).
			Where("boss_id = ? AND status = ? AND listening_cutoff_at IS NULL", event.BossID, "active").
			Updates(map[string]interface{}{"max_hp": event.MaxHP, "current_hp": event.CurrentHP, "is_killed": event.IsKilled,
				"participant_count": event.ParticipantCount, "live_refreshed_at": completedAt, "live_refresh_incomplete": incomplete,
				"listening_cutoff_at": event.ListeningCutoffAt, "closing_sample_started_at": event.ClosingSampleStartedAt})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("WORLD_BOSS_ACTIVE_STATE_CHANGED")
		}
		return nil
	})
	log.Printf("Boss刷新完成: boss=%s participants=%d failures=%d duration_ms=%d", textfmt.FormatPlainValue(event.BossID), len(participants), countActivityFailures(failures), time.Since(refreshAt).Milliseconds())
	return event, totalDamage, err
}
