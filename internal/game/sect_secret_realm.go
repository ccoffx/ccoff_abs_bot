package game

import (
	"errors"
	"fmt"
	"hash/fnv"
	"html"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/background"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func createSectSecretRealmEventInTx(tx *gorm.DB, event *model.SectSecretRealmEvent) error {
	if tx == nil || event == nil {
		return fmt.Errorf("SECT_SECRET_REALM_EVENT_INVALID")
	}
	entry := *event
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_SECRET_REALM_EVENT_CREATE_MISSED")
	}
	*event = entry
	return nil
}

func sectSecretRealmPointDescriptionName(name string) string {
	return textfmt.LotteryDisplayText(name, 80, "-")
}

func createSectSecretRealmParticipantIfMissingInTx(tx *gorm.DB, participant *model.SectSecretRealmParticipant) error {
	if tx == nil || participant == nil {
		return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_INVALID")
	}
	entry := *participant
	entry.RealmID = textfmt.FormatPlainValue(entry.RealmID)
	entry.UserName = textfmt.FormatPlainValue(entry.UserName)
	if entry.RealmID == "" || entry.SectID == 0 || entry.UserID == 0 || strings.TrimSpace(entry.AbsUserID) == "" {
		return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_INVALID")
	}
	res := tx.Clauses(sectSecretRealmParticipantOnConflict()).Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	*participant = entry
	return nil
}

const (
	sectSecretRealmName = "听潮秘境"

	sectSecretRealmDuration = 2 * time.Hour

	sectSecretRealmBaseCost     = 100
	sectSecretRealmCostPerLevel = 30

	sectSecretRealmMinDeltaHours          = 0.5
	sectSecretRealmHighMinDeltaHours      = 0.75
	sectSecretRealmLimitedMinDeltaHours   = 0.5
	sectSecretRealmMaxRewardPoints        = 18
	sectSecretRealmHighMaxRewardPoints    = 30
	sectSecretRealmLimitedMaxRewardPoints = 20
	sectSecretRealmMaxRewardContribution  = 12
	sectSecretRealmMaxRewardPrestige      = 10

	sectSecretRealmWeeklyOpenLimit = 2
	sectSecretRealmNormalPointRate = 6.0
	sectSecretRealmHighPointRate   = 7.0

	sectSecretRealmPressureFullHours    = 2.0
	sectSecretRealmPressureAfterRate    = 0.5
	sectSecretRealmSettlementStaleAfter = 30 * time.Minute

	SectSecretRealmTokenItemName = "秘境信物"
)

var sectSecretRealmRankOrder = "delta_hours DESC, raw_delta_seconds DESC, created_at ASC"

// Track in-flight realm work through a shared barrier. Per-event turns prevent
// duplicate refresh/settlement while allowing different realms to run together.
var sectSecretRealmLiveRefreshMu sync.RWMutex

type sectSecretRealmListeningSnapshot struct {
	EffectiveHours float64
	DayKey         string
	DaySeconds     float64
	FetchedAt      time.Time
}

type sectSecretRealmRewardMultiplier struct {
	ContributionPercent int
	PrestigePercent     int
}

type sectSecretRealmRawDeltaDetail struct {
	ObservedDeltaSeconds float64
	WallClockCapSeconds  float64
	DeltaSeconds         float64
	WasCapped            bool
}

func HandleSectSecretRealmCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.From == nil {
		return false
	}

	text = strings.TrimSpace(text)
	action, profileKey, args, ok := parseSectSecretRealmCommand(text)
	if !ok {
		return false
	}

	telegram.RegisterIncomingGroupCommandForAutoDelete(msg)

	switch action {
	case "status":
		handleSectSecretRealmStatus(bot, msg)
	case "open":
		handleOpenSectSecretRealm(bot, msg, profileKey, false)
	case "confirm_open":
		handleOpenSectSecretRealm(bot, msg, profileKey, true)
	case "join":
		handleJoinSectSecretRealm(bot, msg)
	case "settle":
		handleSettleSectSecretRealmCommand(bot, msg)
	case "rank":
		handleSectSecretRealmRank(bot, msg)
	case "detail":
		handleSectSecretRealmDetail(bot, msg, args)
	}

	return true
}

func parseSectSecretRealmCommand(text string) (action string, profileKey string, args []string, ok bool) {
	text = strings.TrimSpace(text)
	switch text {
	case "宗门秘境":
		return "status", SectSecretRealmProfileNormal, nil, true
	case "开启宗门秘境", "开启普通宗门秘境":
		return "open", SectSecretRealmProfileNormal, nil, true
	case "确认开启宗门秘境", "确认开启普通宗门秘境":
		return "confirm_open", SectSecretRealmProfileNormal, nil, true
	case "开启高阶宗门秘境":
		return "open", sectSecretRealmProfileHigh, nil, true
	case "确认开启高阶宗门秘境":
		return "confirm_open", sectSecretRealmProfileHigh, nil, true
	case "开启限时宗门秘境":
		return "open", sectSecretRealmProfileLimited, nil, true
	case "确认开启限时宗门秘境":
		return "confirm_open", sectSecretRealmProfileLimited, nil, true
	case "进入宗门秘境":
		return "join", SectSecretRealmProfileNormal, nil, true
	case "结算宗门秘境":
		return "settle", SectSecretRealmProfileNormal, nil, true
	case "宗门秘境排行":
		return "rank", SectSecretRealmProfileNormal, nil, true
	}
	if strings.HasPrefix(text, "宗门秘境明细") {
		return "detail", SectSecretRealmProfileNormal, strings.Fields(strings.TrimSpace(strings.TrimPrefix(text, "宗门秘境明细"))), true
	}
	return "", "", nil, false
}

func StartSectSecretRealmScheduler(bot *tgbotapi.BotAPI) {
	go func() {
		ticker := time.NewTicker(activitySchedulerInterval)
		defer ticker.Stop()

		for now := range ticker.C {
			go refreshActiveSectSecretRealms(bot, now)
			go settleExpiredSectSecretRealms(bot, now)
		}
	}()

	log.Println("✅ 宗门秘境调度器已启动：每 15 秒巡检活动，约每 2 分钟刷新进度")
}

func getSectSecretRealmProfileCost(profile SectSecretRealmProfileConfig, level int) int {
	if level < 1 {
		level = 1
	}
	cost := profile.BaseCost + level*profile.CostPerLevel
	if cost < 0 {
		return 0
	}
	return cost
}

func sectSecretRealmProfileDuration(profile SectSecretRealmProfileConfig) time.Duration {
	if profile.DurationMinutes <= 0 {
		return sectSecretRealmDuration
	}
	return time.Duration(profile.DurationMinutes) * time.Minute
}

func canOperateSectSecretRealm(role string) bool {
	return role == SectRoleOwner || role == SectRoleElder
}

func sectSecretRealmCapEnd(eventEnd time.Time, settledAt time.Time) time.Time {
	if eventEnd.IsZero() {
		return settledAt
	}
	if settledAt.IsZero() || eventEnd.Before(settledAt) {
		return eventEnd
	}
	return settledAt
}

func sectSecretRealmWallClockCapSeconds(joinedAt time.Time, eventStart time.Time, eventEnd time.Time, settledAt time.Time) float64 {
	start := joinedAt
	if start.IsZero() || start.Before(eventStart) {
		start = eventStart
	}
	end := sectSecretRealmCapEnd(eventEnd, settledAt)
	if end.IsZero() || !end.After(start) {
		return 0
	}
	return end.Sub(start).Seconds()
}

func CalculateSectSecretRealmRawDeltaDetail(baseRawSeconds float64, finalRawSeconds float64, joinedAt time.Time, eventStart time.Time, eventEnd time.Time, settledAt time.Time) sectSecretRealmRawDeltaDetail {
	if baseRawSeconds < 0 {
		baseRawSeconds = 0
	}
	if finalRawSeconds < 0 {
		finalRawSeconds = 0
	}
	delta := finalRawSeconds - baseRawSeconds
	capSeconds := sectSecretRealmWallClockCapSeconds(joinedAt, eventStart, eventEnd, settledAt)
	detail := sectSecretRealmRawDeltaDetail{
		ObservedDeltaSeconds: delta,
		WallClockCapSeconds:  capSeconds,
	}
	if delta <= 0 {
		return detail
	}
	if delta > capSeconds {
		detail.WasCapped = true
		if capSeconds > 0 {
			detail.DeltaSeconds = capSeconds
		}
		return detail
	}
	detail.DeltaSeconds = delta
	return detail
}

func calculateSectSecretRealmSuppressedHoursForProfile(rawDeltaSeconds float64, profile SectSecretRealmProfileConfig) float64 {
	if rawDeltaSeconds <= 0 {
		return 0
	}
	rawHours := rawDeltaSeconds / 3600.0
	if rawHours <= profile.PressureFullHours {
		return rawHours
	}
	return profile.PressureFullHours + (rawHours-profile.PressureFullHours)*profile.PressureAfterRate
}

func sectSecretRealmGuardianBonusPercentForProfile(major int, profile SectSecretRealmProfileConfig) int {
	bonus := 0
	for _, rule := range profile.GuardianBonuses {
		if major >= rule.MinMajorRealm && rule.BonusPercent > bonus {
			bonus = rule.BonusPercent
		}
	}
	return bonus
}

func applySectSecretRealmHourBonus(hours float64, bonusPercent int) float64 {
	if hours <= 0 {
		return 0
	}
	if bonusPercent <= 0 {
		return hours
	}
	return hours * float64(100+bonusPercent) / 100.0
}

func sectSecretRealmGuardianForProfile(participants []model.SectSecretRealmParticipant, profile SectSecretRealmProfileConfig) (model.SectSecretRealmParticipant, int) {
	var guardian model.SectSecretRealmParticipant
	for _, p := range participants {
		if sectSecretRealmGuardianBonusPercentForProfile(p.MajorRealm, profile) <= 0 {
			continue
		}
		if guardian.UserID == 0 ||
			p.MajorRealm > guardian.MajorRealm ||
			(p.MajorRealm == guardian.MajorRealm && p.MinorRealm > guardian.MinorRealm) ||
			(p.MajorRealm == guardian.MajorRealm && p.MinorRealm == guardian.MinorRealm && p.CreatedAt.Before(guardian.CreatedAt)) {
			guardian = p
		}
	}
	if guardian.UserID == 0 {
		return model.SectSecretRealmParticipant{}, 0
	}
	return guardian, sectSecretRealmGuardianBonusPercentForProfile(guardian.MajorRealm, profile)
}

func SectSecretRealmRewardMultiplierForProfile(major int, profile SectSecretRealmProfileConfig) sectSecretRealmRewardMultiplier {
	multiplier := sectSecretRealmRewardMultiplier{ContributionPercent: 100, PrestigePercent: 100}
	for _, rule := range profile.Multipliers {
		if major >= rule.MinMajorRealm {
			multiplier = sectSecretRealmRewardMultiplier{
				ContributionPercent: rule.ContributionPercent,
				PrestigePercent:     rule.PrestigePercent,
			}
		}
	}
	return multiplier
}

func sectSecretRealmEligibleDropRules(major int, profile SectSecretRealmProfileConfig) []SectSecretRealmDropCfg {
	eligible := make([]SectSecretRealmDropCfg, 0, len(profile.DropRules))
	for _, rule := range profile.DropRules {
		itemName := strings.TrimSpace(rule.ItemName)
		if major < rule.MinMajorRealm || itemName == "" || rule.Quantity <= 0 || rule.ChancePercent <= 0 {
			continue
		}
		rule.ItemName = itemName
		eligible = append(eligible, rule)
	}
	return eligible
}

func sectSecretRealmStableDropScore(realmID string, userID int64, major int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(fmt.Sprintf("%s:%d:%d", strings.TrimSpace(realmID), userID, major)))
	return int(h.Sum32() % 100)
}

func sectSecretRealmStableDropItemScore(realmID string, userID int64, major int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(fmt.Sprintf("item:%s:%d:%d", strings.TrimSpace(realmID), userID, major)))
	return int(h.Sum32() % 1000003)
}

// 高阶修士可掉全部已解锁档位；同档位中更高门槛物品权重略高，但低阶种子仍保留机会。
// 低阶修士只解锁低阶档位，因此不会掉出更高门槛物品。
func sectSecretRealmDropWeight(rule SectSecretRealmDropCfg) int {
	// 基础权重使用配置概率，再按门槛做轻微上浮。
	weight := rule.ChancePercent * (10 + rule.MinMajorRealm*3)
	if weight <= 0 {
		return 0
	}
	return weight
}

func sectSecretRealmDropForScoreWithProfile(major int, deltaHours float64, score int, itemScore int, profile SectSecretRealmProfileConfig) (string, int) {
	if deltaHours+0.000001 < profile.MinDeltaHours {
		return "", 0
	}
	eligible := sectSecretRealmEligibleDropRules(major, profile)
	if len(eligible) == 0 {
		return "", 0
	}

	hitChance := 0
	totalWeight := 0
	for _, rule := range eligible {
		if rule.ChancePercent > hitChance {
			hitChance = rule.ChancePercent
		}
		totalWeight += sectSecretRealmDropWeight(rule)
	}
	if hitChance <= 0 || totalWeight <= 0 {
		return "", 0
	}

	if score < 0 {
		score = 0
	}
	score = score % 100
	if score >= hitChance {
		return "", 0
	}

	if itemScore < 0 {
		itemScore = 0
	}
	cursor := itemScore % totalWeight
	for _, rule := range eligible {
		weight := sectSecretRealmDropWeight(rule)
		if cursor < weight {
			return rule.ItemName, rule.Quantity
		}
		cursor -= weight
	}
	last := eligible[len(eligible)-1]
	return last.ItemName, last.Quantity
}

func sectSecretRealmDropForParticipantWithProfile(realmID string, userID int64, major int, deltaHours float64, profile SectSecretRealmProfileConfig) (string, int) {
	score := sectSecretRealmStableDropScore(realmID, userID, major)
	itemScore := sectSecretRealmStableDropItemScore(realmID, userID, major)
	return sectSecretRealmDropForScoreWithProfile(major, deltaHours, score, itemScore, profile)
}

func sectSecretRealmRealmMarkdown(major int, minor int) string {
	return textfmt.EscapeMarkdown(GetRealmName(&model.Cultivation{MajorRealm: major, MinorRealm: minor}))
}

func sectSecretRealmRealmHTML(major int, minor int) string {
	return html.EscapeString(GetRealmName(&model.Cultivation{MajorRealm: major, MinorRealm: minor}))
}

func sectSecretRealmDropMarkdown(itemName string, quantity int) string {
	itemName = strings.TrimSpace(itemName)
	if itemName == "" || quantity <= 0 {
		return "无"
	}
	return fmt.Sprintf("%s x`%d`", textfmt.InventoryItemMarkdownName(itemName), quantity)
}

func sectSecretRealmGuardianSummaryMarkdown(event model.SectSecretRealmEvent) string {
	if event.GuardianUserID == 0 || event.GuardianBonusPercent <= 0 {
		return "护道者：无\n"
	}
	return fmt.Sprintf(
		"护道者：%s（%s，加持 +`%d%%`）\n",
		textfmt.TelegramNameMention(event.GuardianUserID, storage.GroupNameIn(storage.DB, event.GuardianUserID, event.GuardianName), textfmt.TelegramNameMaxUTF16),
		sectSecretRealmRealmMarkdown(event.GuardianMajorRealm, event.GuardianMinorRealm),
		event.GuardianBonusPercent,
	)
}

func sectSecretRealmDropHTML(itemName string, quantity int) string {
	itemName = strings.TrimSpace(itemName)
	if itemName == "" || quantity <= 0 {
		return "无"
	}
	return fmt.Sprintf("%s x<code>%d</code>", html.EscapeString(itemName), quantity)
}

func sectSecretRealmGuardianSummaryHTML(event model.SectSecretRealmEvent) string {
	if event.GuardianUserID == 0 || event.GuardianBonusPercent <= 0 {
		return "护道者：无\n"
	}
	name := storage.GroupNameIn(storage.DB, event.GuardianUserID, event.GuardianName)
	return fmt.Sprintf("护道者：%s（%s，加持 +<code>%d%%</code>）\n", textfmt.TelegramNameHTML(event.GuardianUserID, name),
		sectSecretRealmRealmHTML(event.GuardianMajorRealm, event.GuardianMinorRealm), event.GuardianBonusPercent)
}

func applySectSecretRealmRewardMultiplier(base int, percent int) int {
	if base <= 0 {
		return 0
	}
	if percent <= 0 {
		percent = 100
	}
	return int(math.Floor(float64(base) * float64(percent) / 100.0))
}

func refreshSectSecretRealmLiveProgress(event model.SectSecretRealmEvent) (model.SectSecretRealmEvent, error) {
	if event.RealmID == "" || event.Status != "active" {
		return event, nil
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		return event, err
	}
	var participants []model.SectSecretRealmParticipant
	if err := storage.DB.Where("realm_id = ?", event.RealmID).Find(&participants).Error; err != nil {
		return event, err
	}

	refreshAt := time.Now()
	processed := make([]bool, len(participants))
	failures := make([]error, len(participants))
	jobs := make(chan int)
	var workers sync.WaitGroup
	// Leave shared ABS capacity for personal queries; each participant keeps
	// its own evidence and writes, and guardian calculation waits for all workers.
	for range min(listeningSyncWorkers-1, len(participants)) {
		workers.Go(func() {
			for i := range jobs {
				processed[i], failures[i] = refreshSectSecretRealmLiveParticipant(&participants[i], event, refreshAt)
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
			log.Printf("宗门秘境实时刷新参与者失败: realm=%s user=%d err=%s", textfmt.FormatPlainValue(event.RealmID), participants[i].UserID, textfmt.FormatPlainError(err))
		}
	}

	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		lock := tx.Model(&model.SectSecretRealmEvent{}).Where("realm_id = ? AND status = ?", event.RealmID, "active").UpdateColumn("status", "active")
		if lock.Error != nil {
			return lock.Error
		}
		if lock.RowsAffected != 1 {
			return fmt.Errorf("SECT_SECRET_REALM_EVENT_REFRESH_MISSED")
		}
		for i, p := range participants {
			eligible, err := activityLiveParticipantEligible(tx, p.UserID, p.AbsUserID, event.SectID)
			if err != nil {
				return err
			}
			if !eligible {
				processed[i], failures[i] = false, nil
			}
		}
		incomplete = countActivityFailures(failures) > 0
		eligibleParticipants := make([]model.SectSecretRealmParticipant, 0, len(participants))
		for i := range participants {
			if processed[i] || failures[i] != nil {
				eligibleParticipants = append(eligibleParticipants, participants[i])
			}
		}

		guardian, guardianBonusPercent := sectSecretRealmGuardianForProfile(eligibleParticipants, profile)
		event.GuardianBonusPercent = guardianBonusPercent
		if guardian.UserID != 0 {
			event.GuardianUserID = guardian.UserID
			event.GuardianName = guardian.UserName
			event.GuardianMajorRealm = guardian.MajorRealm
			event.GuardianMinorRealm = guardian.MinorRealm
		} else {
			event.GuardianUserID = 0
			event.GuardianName = ""
			event.GuardianMajorRealm = 0
			event.GuardianMinorRealm = 0
		}

		totalDeltaHours := 0.0
		totalPoints := 0
		totalContribution := 0
		totalPrestige := 0
		totalDrops := 0
		for i := range participants {
			p := &participants[i]
			if failures[i] != nil && p.GuardianBonusPercent == guardianBonusPercent {
				// Keep the saved preview only while its shared bonus is unchanged.
				// A different guardian must reprice even failed samples using their
				// last saved listening progress, without another ABS request.
				totalDeltaHours += p.DeltaHours
				totalPoints += p.RewardPoints
				totalContribution += p.RewardContribution
				totalPrestige += p.RewardPrestige
				totalDrops += p.RewardDropQuantity
				continue
			}
			if !processed[i] && failures[i] == nil {
				if err := clearSectSecretRealmParticipantComputedRewardInTx(tx, *p, "ineligible_for_live_preview"); err != nil {
					return err
				}
				continue
			}
			p.SuppressedHours = calculateSectSecretRealmSuppressedHoursForProfile(p.RawDeltaSeconds, profile)

			p.DeltaHours = applySectSecretRealmHourBonus(p.SuppressedHours, guardianBonusPercent)
			p.GuardianBonusPercent = guardianBonusPercent
			multiplier := SectSecretRealmRewardMultiplierForProfile(p.MajorRealm, profile)
			p.PointBonusPercent = sectSecretRealmPointRealmBonusForProfile(p.MajorRealm, profile)
			p.ContributionBonusPercent = multiplier.ContributionPercent - 100
			p.PrestigeBonusPercent = multiplier.PrestigePercent - 100
			p.RewardPoints, p.RewardContribution, p.RewardPrestige = calculateSectSecretRealmRewardsForProfile(p.DeltaHours, p.MajorRealm, profile)
			p.RewardDropItem, p.RewardDropQuantity = sectSecretRealmDropForParticipantWithProfile(event.RealmID, p.UserID, p.MajorRealm, p.DeltaHours, profile)

			res := tx.Model(&model.SectSecretRealmParticipant{}).
				Where("id = ? AND EXISTS (SELECT 1 FROM sect_secret_realm_events WHERE realm_id = ? AND status = ?)", p.ID, event.RealmID, "active").
				Updates(map[string]interface{}{
					"major_realm":                p.MajorRealm,
					"minor_realm":                p.MinorRealm,
					"final_hours":                p.FinalHours,
					"final_raw_seconds":          p.FinalRawSeconds,
					"observed_raw_delta_seconds": p.ObservedRawDeltaSeconds,
					"wall_clock_cap_seconds":     p.WallClockCapSeconds,
					"raw_delta_seconds":          p.RawDeltaSeconds,
					"suppressed_hours":           p.SuppressedHours,
					"delta_hours":                p.DeltaHours,
					"raw_capped":                 p.RawCapped,
					"reward_points":              p.RewardPoints,
					"reward_contribution":        p.RewardContribution,
					"reward_prestige":            p.RewardPrestige,
					"point_bonus_percent":        p.PointBonusPercent,
					"contribution_bonus_percent": p.ContributionBonusPercent,
					"prestige_bonus_percent":     p.PrestigeBonusPercent,
					"guardian_bonus_percent":     p.GuardianBonusPercent,
					"reward_drop_item":           p.RewardDropItem,
					"reward_drop_quantity":       p.RewardDropQuantity,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_REFRESH_MISSED")
			}

			totalDeltaHours += p.DeltaHours
			totalPoints += p.RewardPoints
			totalContribution += p.RewardContribution
			totalPrestige += p.RewardPrestige
			totalDrops += p.RewardDropQuantity
		}

		completedAt := time.Now()
		event.LiveRefreshedAt = &completedAt
		event.LiveRefreshIncomplete = incomplete
		if inActivityClosingSampleWindow(event.EndAt, refreshAt) {
			event.ClosingSampleStartedAt = &refreshAt
		}
		// Entry can commit while ABS sampling is in flight. Count the committed
		// rows in this publication transaction instead of restoring the old list.
		var participantCount int64
		if err := tx.Model(&model.SectSecretRealmParticipant{}).Where("realm_id = ?", event.RealmID).Count(&participantCount).Error; err != nil {
			return err
		}
		event.ParticipantCount = int(participantCount)
		event.TotalDeltaHours = totalDeltaHours
		event.TotalRewardPoints = totalPoints
		event.TotalRewardContribution = totalContribution
		event.TotalRewardPrestige = totalPrestige
		event.TotalRewardDrops = totalDrops

		res := tx.Model(&model.SectSecretRealmEvent{}).
			Where("realm_id = ? AND status = ?", event.RealmID, "active").
			Updates(map[string]interface{}{
				"live_refreshed_at":         completedAt,
				"live_refresh_incomplete":   incomplete,
				"closing_sample_started_at": event.ClosingSampleStartedAt,
				"participant_count":         event.ParticipantCount,
				"total_delta_hours":         event.TotalDeltaHours,
				"total_reward_points":       event.TotalRewardPoints,
				"total_reward_contribution": event.TotalRewardContribution,
				"total_reward_prestige":     event.TotalRewardPrestige,
				"total_reward_drops":        event.TotalRewardDrops,
				"guardian_user_id":          event.GuardianUserID,
				"guardian_name":             event.GuardianName,
				"guardian_major_realm":      event.GuardianMajorRealm,
				"guardian_minor_realm":      event.GuardianMinorRealm,
				"guardian_bonus_percent":    event.GuardianBonusPercent,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SECT_SECRET_REALM_EVENT_REFRESH_MISSED")
		}

		return nil
	})
	log.Printf("秘境刷新完成: realm=%s participants=%d failures=%d duration_ms=%d", textfmt.FormatPlainValue(event.RealmID), len(participants), countActivityFailures(failures), time.Since(refreshAt).Milliseconds())
	return event, err
}

func sectSecretRealmCultivationSnapshot(userID int64) (int, int) {
	cul := GetOrCreateCultivation(userID)
	if cul == nil {
		return 0, 1
	}
	return cul.MajorRealm, cul.MinorRealm
}

func sectSecretRealmOpenErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrNotInSect):
		return "NOT_IN_SECT"
	case errors.Is(err, storage.ErrSectNoPermission):
		return "NO_PERMISSION"
	case errors.Is(err, storage.ErrSectSecretRealmAlreadyActive):
		return "REALM_ALREADY_ACTIVE"
	case errors.Is(err, storage.ErrSectSecretRealmWeeklyLimit):
		return "REALM_WEEKLY_LIMIT"
	case errors.Is(err, storage.ErrSectFundsNotEnough):
		return "FUNDS_NOT_ENOUGH"
	case err != nil:
		return storage.FallbackBusinessErrorCode(err)
	default:
		return ""
	}
}

func sectSecretRealmWeeklyOpenWindow(now time.Time) (time.Time, time.Time) {
	start := SectWeekStart(now)
	return start, start.AddDate(0, 0, 7)
}

func countSectSecretRealmWeeklyOpenTx(tx *gorm.DB, sectID int64, now time.Time) (int64, error) {
	if tx == nil {
		tx = storage.DB
	}
	if tx == nil || sectID == 0 {
		return 0, nil
	}

	start, end := sectSecretRealmWeeklyOpenWindow(now)
	var count int64
	err := tx.Model(&model.SectSecretRealmEvent{}).
		Where("sect_id = ? AND created_at >= ? AND created_at < ?", sectID, start, end).
		Count(&count).Error
	return count, err
}

func getActiveSectSecretRealmTxChecked(tx *gorm.DB, sectID int64, now time.Time) (model.SectSecretRealmEvent, error) {
	if tx == nil {
		tx = storage.DB
	}
	if tx == nil {
		return model.SectSecretRealmEvent{}, fmt.Errorf("SECT_SECRET_REALM_DB_UNAVAILABLE")
	}

	var event model.SectSecretRealmEvent
	err := tx.Where("sect_id = ? AND status = ? AND start_at <= ? AND end_at > ?", sectID, "active", now, now).
		Order("start_at DESC").
		First(&event).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.SectSecretRealmEvent{}, storage.ErrSectSecretRealmNotActive
		}
		return model.SectSecretRealmEvent{}, err
	}

	return event, nil
}

func canJoinSectSecretRealmAt(event model.SectSecretRealmEvent, now time.Time) bool {
	if event.RealmID == "" || event.Status != "active" {
		return false
	}
	return !now.Before(event.StartAt) && now.Before(event.EndAt)
}

func getActiveOrLatestSectSecretRealmChecked(sectID int64, now time.Time) (model.SectSecretRealmEvent, error) {
	if event, err := getActiveSectSecretRealmTxChecked(storage.DB, sectID, now); err == nil {
		return event, nil
	} else if !errors.Is(err, storage.ErrSectSecretRealmNotActive) {
		return model.SectSecretRealmEvent{}, err
	}
	if storage.DB == nil {
		return model.SectSecretRealmEvent{}, fmt.Errorf("SECT_SECRET_REALM_DB_UNAVAILABLE")
	}

	var event model.SectSecretRealmEvent
	err := storage.DB.Where("sect_id = ?", sectID).
		Order("start_at DESC").
		First(&event).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.SectSecretRealmEvent{}, storage.ErrSectSecretRealmNotActive
		}
		return model.SectSecretRealmEvent{}, err
	}

	return event, nil
}

func refreshActiveSectSecretRealms(bot *tgbotapi.BotAPI, now time.Time) {
	var events []model.SectSecretRealmEvent
	if err := storage.DB.Where("status = ? AND start_at <= ? AND end_at > ?", "active", now, now).Find(&events).Error; err != nil {
		log.Printf("⚠️ 查询进行中宗门秘境失败，已跳过本轮实时刷新: now=%s err=%s", textfmt.FormatPlainValue(now.Format(time.RFC3339)), textfmt.FormatPlainError(err))
		return
	}

	runActivityEventBatch(len(events), func(i int) {
		event := events[i]
		if !sectSecretRealmLiveRefreshDue(event, now) {
			return
		}
		refreshed, ran, err := tryRefreshSectSecretRealmLiveProgress(event)
		if !ran {
			return
		}
		if err != nil {
			log.Printf("⚠️ 宗门秘境实时刷新失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
			return
		}
		ensureSectSecretRealmLiveBoard(bot, refreshed)
	})
}

func replySectSecretRealmMemberReadFailure(bot *tgbotapi.BotAPI, chatID int64, userID int64, action string, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 您当前没有加入宗门。")
		return
	}
	log.Printf("⚠️ 宗门秘境%s成员档案读取失败: user=%d err=%s", textfmt.FormatPlainValue(action), userID, textfmt.FormatPlainError(err))
	telegram.ReplyText(bot, chatID, "❌ 宗门成员档案读取失败，请稍后重试。")
}

func replySectSecretRealmSectReadFailure(bot *tgbotapi.BotAPI, chatID int64, userID int64, sectID int64, action string, err error) {
	log.Printf("⚠️ 宗门秘境%s宗门档案读取失败: sect=%d user=%d err=%s", textfmt.FormatPlainValue(action), sectID, userID, textfmt.FormatPlainError(err))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		telegram.ReplyText(bot, chatID, "❌ 宗门档案异常。")
		return
	}
	telegram.ReplyText(bot, chatID, "❌ 宗门档案读取失败，请稍后重试。")
}

func handleSectSecretRealmStatus(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "状态", err)
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		replySectSecretRealmSectReadFailure(bot, chatID, userID, member.SectID, "状态", err)
		return
	}

	now := time.Now()
	event, realmErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, now)

	if errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		cfg := loadSectSecretRealmConfig()
		normalProfile, _ := cfg.Profile(SectSecretRealmProfileNormal)
		cost := getSectSecretRealmProfileCost(normalProfile, sect.Level)
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"🏯 **%s · 宗门秘境**\n\n"+
				"当前没有秘境记录。\n\n"+
				"普通秘境消耗：宗门资金 `%d`\n"+
				"普通秘境持续：`%d` 分钟\n\n"+
				"宗主或长老可发送：`开启宗门秘境` / `开启高阶宗门秘境`",
			textfmt.EscapeMarkdown(sect.Name),
			cost,
			normalProfile.DurationMinutes,
		))
		return
	}
	if realmErr != nil {
		log.Printf("⚠️ 宗门秘境状态读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(realmErr))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境状态暂时读取失败，请稍后重试。")
		return
	}
	if !canJoinSectSecretRealmAt(event, now) {
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"🏯 **%s · 宗门秘境**\n\n"+
				"当前没有可参加的宗门秘境。\n\n"+
				"宗主或长老可发送：`开启宗门秘境` / `开启高阶宗门秘境`\n"+
				"已结束秘境可发送：`宗门秘境排行` 查看最近一次榜单。",
			textfmt.EscapeMarkdown(sect.Name),
		))
		return
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境状态配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 秘境配置快照读取失败，请联系管理员处理。")
		return
	}

	statusText := "进行中"
	if event.Status == "settled" {
		statusText = "已结算"
	} else if event.Status == "settling" {
		statusText = "结算中"
	}

	timeText := ""
	if event.Status == "active" {
		remaining := int(time.Until(event.EndAt).Minutes())
		if remaining < 0 {
			remaining = 0
		}
		timeText = fmt.Sprintf("剩余时间：`%d` 分钟\n", remaining)
	}
	guardianText := ""
	if event.Status == "settled" || event.GuardianBonusPercent > 0 {
		guardianText = sectSecretRealmGuardianSummaryMarkdown(event)
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"🏯 **%s · 宗门秘境**\n\n"+
			"秘境：**%s**\n"+
			"状态：`%s`\n"+
			"%s"+
			"%s"+
			"档位：`%s`\n"+
			"秘境口径：原始听书增量按墙钟封顶，前 `%.1f` 小时全额计入，之后按 `%.0f%%` 计入。\n"+
			"参与人数：`%d`\n"+
			"累计新增净修为：`%.1f` 小时\n"+
			"累计积分奖励：`%d`\n"+
			"累计贡献奖励：`%d`\n"+
			"累计声望奖励：`%d`\n"+
			"累计掉落：`%d`\n\n"+
			"可用指令：`进入宗门秘境` / `宗门秘境排行`%s",
		textfmt.EscapeMarkdown(sect.Name),
		textfmt.EscapeMarkdown(event.Name),
		statusText,
		timeText,
		guardianText,
		textfmt.EscapeMarkdown(profile.Name),
		profile.PressureFullHours,
		profile.PressureAfterRate*100,
		event.ParticipantCount,
		event.TotalDeltaHours,
		event.TotalRewardPoints,
		event.TotalRewardContribution,
		event.TotalRewardPrestige,
		event.TotalRewardDrops,
		sectSecretRealmLiveRefreshNotice(event),
	))
}

func handleOpenSectSecretRealm(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, profileKey string, confirmed bool) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "开启", err)
		return
	}

	if !canOperateSectSecretRealm(member.Role) {
		telegram.ReplyText(bot, chatID, "❌ 只有宗主或长老可以开启宗门秘境。")
		return
	}

	var sect model.Sect
	if err := storage.DB.Where("id = ?", member.SectID).First(&sect).Error; err != nil {
		replySectSecretRealmSectReadFailure(bot, chatID, userID, member.SectID, "开启", err)
		return
	}

	cfg, cfgErr := LoadSectSecretRealmConfigChecked()
	if cfgErr != nil {
		log.Printf("⚠️ 宗门秘境开启配置读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(cfgErr))
		telegram.ReplyText(bot, chatID, "❌ 宗门秘境配置暂时读取失败，请稍后重试。")
		return
	}
	profile, ok := cfg.Profile(profileKey)
	if !ok || !profile.Enabled {
		telegram.ReplyText(bot, chatID, "❌ 该秘境档位尚未开放。")
		return
	}
	if sect.Level < profile.MinSectLevel {
		telegram.ReplyText(bot, chatID, fmt.Sprintf("❌ 开启%s需要宗门等级达到 `%d`。", textfmt.EscapeMarkdown(profile.Name), profile.MinSectLevel))
		return
	}

	cost := getSectSecretRealmProfileCost(profile, sect.Level)
	weeklyUsageText := ""
	if weeklyUsed, err := countSectSecretRealmWeeklyOpenTx(storage.DB, member.SectID, time.Now()); err == nil {
		weeklyUsageText = fmt.Sprintf("本周开启次数：`%d/%d`\n", weeklyUsed, sectSecretRealmWeeklyOpenLimit)
	}
	confirmCommand := "确认开启宗门秘境"
	switch profile.Key {
	case sectSecretRealmProfileHigh:
		confirmCommand = "确认开启高阶宗门秘境"
	case sectSecretRealmProfileLimited:
		confirmCommand = "确认开启限时宗门秘境"
	}

	if !confirmed {
		telegram.ReplyText(bot, chatID, fmt.Sprintf(
			"⚠️ **开启宗门秘境确认**\n\n"+
				"宗门：**%s**\n"+
				"秘境：**%s**\n"+
				"档位：`%s`\n"+
				"持续时间：`%d` 分钟\n"+
				"消耗宗门资金：`%d`\n"+
				"当前宗门资金：`%d`\n"+
				"%s\n"+
				"参与境界门槛：%s\n"+
				"结算口径：只计 ABS 会话可证明发生在加入后、秘境结束前的听书时长，前 `%.1f` 小时全额计入；高境界道友有奖励加成，符合条件者可为全体护道。\n\n"+
				"确认开启请发送：`%s`",
			textfmt.EscapeMarkdown(sect.Name),
			textfmt.EscapeMarkdown(profile.Name),
			textfmt.EscapeMarkdown(profile.Key),
			profile.DurationMinutes,
			cost,
			sect.Funds,
			weeklyUsageText,
			sectSecretRealmRealmMarkdown(profile.MinMajorRealm, 0),
			profile.PressureFullHours,
			confirmCommand,
		))
		return
	}

	now := time.Now()
	var realmID string
	var sectName string
	var weeklyUsedAfter int64
	profileSnapshot := sectSecretRealmProfileSnapshot(profile)

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var txMember model.SectMember
		if err := loadSectMemberByUserInTx(tx, userID, &txMember, false); err != nil {
			return err
		}

		if !canOperateSectSecretRealm(txMember.Role) {
			return storage.ErrSectNoPermission
		}

		var txSect model.Sect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", txMember.SectID).
			First(&txSect).Error; err != nil {
			return err
		}
		touchRes := tx.Model(&model.Sect{}).
			Where("id = ?", txSect.ID).
			UpdateColumn("updated_at", gorm.Expr("updated_at"))
		if touchRes.Error != nil {
			return touchRes.Error
		}
		if touchRes.RowsAffected == 0 {
			return fmt.Errorf("SECT_SECRET_REALM_SECT_TOUCH_MISSED")
		}

		if _, activeErr := getActiveSectSecretRealmTxChecked(tx, txMember.SectID, now); activeErr == nil {
			return storage.ErrSectSecretRealmAlreadyActive
		} else if !errors.Is(activeErr, storage.ErrSectSecretRealmNotActive) {
			return activeErr
		}
		if txSect.Level < profile.MinSectLevel {
			return storage.ErrSectNoPermission
		}
		weeklyUsed, err := countSectSecretRealmWeeklyOpenTx(tx, txMember.SectID, now)
		if err != nil {
			return err
		}
		if weeklyUsed >= sectSecretRealmWeeklyOpenLimit {
			return storage.ErrSectSecretRealmWeeklyLimit
		}
		txWeeklyUsedAfter := weeklyUsed + 1

		cost = getSectSecretRealmProfileCost(profile, txSect.Level)

		res := tx.Model(&model.Sect{}).
			Where("id = ? AND funds >= ?", txSect.ID, cost).
			UpdateColumn("funds", gorm.Expr("funds - ?", cost))

		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrSectFundsNotEnough
		}

		txRealmID := fmt.Sprintf("SR-%d-%s", txSect.ID, security.GenerateRandomCode(10))
		txSectName := txSect.Name

		event := model.SectSecretRealmEvent{
			Model:          gorm.Model{CreatedAt: now, UpdatedAt: now},
			RealmID:        txRealmID,
			SectID:         int64(txSect.ID),
			ChatID:         chatID,
			Name:           profile.Name,
			ProfileKey:     profile.Key,
			ProfileName:    profile.Name,
			ConfigSnapshot: profileSnapshot,
			Status:         "active",
			OpenedByID:     userID,
			OpenedByName:   textfmt.GetTelegramDisplayName(msg.From),
			StartAt:        now,
			EndAt:          now.Add(sectSecretRealmProfileDuration(profile)),
			FundsCost:      cost,
		}

		if event.ProfileKey == sectSecretRealmProfileHigh {
			if err := spiritfire.PrepareEvent(tx, "realm:"+event.RealmID, now, event.ChatID); err != nil {
				return err
			}
		}

		if err := createSectSecretRealmEventInTx(tx, &event); err != nil {
			return err
		}

		fundsAfter, err := readSectFundsInTx(tx, int64(txSect.ID))
		if err != nil {
			return err
		}

		if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
			SectID:       int64(txSect.ID),
			UserID:       userID,
			Delta:        -cost,
			Reason:       fmt.Sprintf("开启宗门秘境【%s】，消耗宗门资金 %d", sectSecretRealmPointDescriptionName(profile.Name), cost),
			RefType:      "sect_secret_realm_open",
			RefID:        txRealmID,
			BalanceAfter: fundsAfter,
		}); err != nil {
			return err
		}
		realmID = txRealmID
		sectName = txSectName
		weeklyUsedAfter = txWeeklyUsedAfter
		return nil
	})

	if err != nil {
		switch sectSecretRealmOpenErrorCode(err) {
		case "NOT_IN_SECT":
			telegram.ReplyText(bot, chatID, "❌ 您当前没有加入宗门。")
		case "NO_PERMISSION":
			telegram.ReplyText(bot, chatID, "❌ 只有宗主或长老可以开启宗门秘境，且宗门等级需满足该档位要求。")
		case "REALM_ALREADY_ACTIVE":
			telegram.ReplyText(bot, chatID, "⚠️ 当前宗门已有进行中的秘境，请勿重复开启。")
		case "REALM_WEEKLY_LIMIT":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("⚠️ 本宗门本周秘境开启次数已达上限 `%d/%d`，普通、高阶和限时秘境合并计算，请下周再开。", sectSecretRealmWeeklyOpenLimit, sectSecretRealmWeeklyOpenLimit))
		case "FUNDS_NOT_ENOUGH":
			telegram.ReplyText(bot, chatID, fmt.Sprintf("❌ 宗门资金不足，开启秘境需要 `%d` 资金。", cost))
		default:
			log.Printf("❌ 开启宗门秘境失败: user=%d sect=%d err=%s", userID, member.SectID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 开启宗门秘境失败，请稍后重试。")
		}
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"🏯 **宗门秘境已开启！**\n\n"+
			"宗门：**%s**\n"+
			"秘境：**%s**\n"+
			"档位：`%s`\n"+
			"持续时间：`%d` 分钟\n"+
			"消耗宗门资金：`%d`\n\n"+
			"本周开启次数：`%d/%d`\n"+
			"秘境期间听书将按秘境专属口径结算，高境界道友可获得额外奖励并为全体护道。\n"+
			"宗门成员可发送：`进入宗门秘境`\n"+
			"秘境编号：`%s`",
		textfmt.EscapeMarkdown(sectName),
		textfmt.EscapeMarkdown(profile.Name),
		textfmt.EscapeMarkdown(profile.Key),
		profile.DurationMinutes,
		cost,
		weeklyUsedAfter,
		sectSecretRealmWeeklyOpenLimit,
		realmID,
	))

	if event, latestErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, time.Now()); latestErr == nil && event.RealmID == realmID {
		ensureSectSecretRealmLiveBoard(bot, event)
	} else if latestErr != nil && !errors.Is(latestErr, storage.ErrSectSecretRealmNotActive) {
		log.Printf("⚠️ 宗门秘境开启后活动重读失败: realm=%s sect=%d err=%s", textfmt.FormatPlainValue(realmID), member.SectID, textfmt.FormatPlainError(latestErr))
	}
}

func handleJoinSectSecretRealm(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", msg.From.ID).First(&member).Error; err != nil {
		replyActivityEntry(bot, msg, "❌ 宗门身份读取失败，请确认已加入宗门。")
		return
	}
	event, err := getActiveSectSecretRealmTxChecked(storage.DB, member.SectID, time.Now())
	if errors.Is(err, storage.ErrSectSecretRealmNotActive) {
		replyActivityEntry(bot, msg, "📜 当前宗门没有开放中的秘境。")
		return
	}
	if err != nil {
		replyActivityEntry(bot, msg, "❌ 秘境状态读取失败，请稍后重试。")
		return
	}
	var user model.User
	if err := storage.DB.Where("telegram_id = ?", msg.From.ID).First(&user).Error; err != nil {
		replyActivityEntry(bot, msg, "❌ 账号档案读取失败，请稍后重试。")
		return
	}
	var existing model.SectSecretRealmParticipant
	err = storage.DB.Where("realm_id = ? AND user_id = ?", event.RealmID, msg.From.ID).First(&existing).Error
	if err == nil {
		if existing.AbsUserID != user.AbsUserID {
			replyActivityEntry(bot, msg, "⚠️ 本次秘境已有参与记录，但账号绑定已变化，无法重新入场。请发送 `宗门秘境明细` 查看记录。")
			return
		}
		replyActivityEntry(bot, msg, activityEntryAlreadyJoinedText(activityEntryRealm))
		return
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		replyActivityEntry(bot, msg, "❌ 参与记录读取失败，请稍后重试。")
		return
	}
	usable, err := storage.UserHasUsableLocalAbsAccountAt(user, time.Now())
	if err != nil || !usable {
		replyActivityEntry(bot, msg, "❌ 进入秘境需要有效且未暂停的 ABS 听书账号。")
		return
	}
	submitActivityEntry(bot, msg, model.ActivityEntryRequest{Kind: activityEntryRealm, EventID: event.RealmID, UserID: msg.From.ID,
		AbsUserID: user.AbsUserID, SectID: member.SectID, MemberID: member.ID, DeadlineAt: event.EndAt})
}

func sectSecretRealmParticipantOnConflict() clause.OnConflict {
	// SQLite cannot match a partial unique index when conflict columns are named
	// without the index predicate, so use plain ON CONFLICT DO NOTHING.
	return clause.OnConflict{DoNothing: true}
}

func handleSettleSectSecretRealmCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "结算", err)
		return
	}

	if !canOperateSectSecretRealm(member.Role) {
		telegram.ReplyText(bot, chatID, "❌ 只有宗主或长老可以结算宗门秘境。")
		return
	}

	var event model.SectSecretRealmEvent
	if err := storage.DB.Where("sect_id = ? AND status = ?", member.SectID, "active").
		Order("start_at DESC").
		First(&event).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			telegram.ReplyText(bot, chatID, "📜 当前没有可结算的宗门秘境。")
		} else {
			log.Printf("⚠️ 宗门秘境手动结算活动读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "📜 宗门秘境结算状态暂时读取失败，请稍后重试。")
		}
		return
	}

	if time.Now().Before(event.EndAt) {
		remaining := int(time.Until(event.EndAt).Minutes())
		if remaining < 1 {
			remaining = 1
		}
		telegram.ReplyText(bot, chatID, fmt.Sprintf("⏳ 秘境尚未关闭，约 `%d` 分钟后可结算。", remaining))
		return
	}

	result := background.Submit("sect_realm_settle:"+event.RealmID, func() { settleSectSecretRealm(bot, event.RealmID, chatID) })
	replyBackgroundSubmission(bot, chatID, result, "秘境结算")
}

func settleExpiredSectSecretRealms(bot *tgbotapi.BotAPI, now time.Time) {
	recoverStaleSectSecretRealmSettlements(now)

	var events []model.SectSecretRealmEvent
	if err := storage.DB.Where("status IN ? AND end_at <= ?", []string{"active", "settling"}, now).Find(&events).Error; err != nil {
		log.Printf("⚠️ 查询到期宗门秘境失败，已跳过本轮结算扫描: now=%s err=%s", textfmt.FormatPlainValue(now.Format(time.RFC3339)), textfmt.FormatPlainError(err))
		return
	}

	runActivityEventBatch(len(events), func(i int) { settleSectSecretRealm(bot, events[i].RealmID, 0) })
}

func recoverStaleSectSecretRealmSettlements(now time.Time) {
	if storage.DB == nil {
		return
	}
	cutoff := now.Add(-sectSecretRealmSettlementStaleAfter)
	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("status = ? AND updated_at < ? AND settled_at IS NULL", "settling", cutoff).
		Update("status", "active")
	if res.Error != nil {
		log.Printf("宗门秘境 settling 恢复扫描失败: cutoff=%s err=%s", textfmt.FormatPlainValue(cutoff.Format(time.RFC3339)), textfmt.FormatPlainError(res.Error))
		return
	}
	if res.RowsAffected > 0 {
		log.Printf("宗门秘境 settling 已恢复为 active: count=%d cutoff=%s", res.RowsAffected, textfmt.FormatPlainValue(cutoff.Format(time.RFC3339)))
	}
}

func settleSectSecretRealm(bot *tgbotapi.BotAPI, realmID string, fallbackChatID int64) {
	// Scheduled settlements have no requester. Manual submissions must receive
	// an outcome even when settlement exits before publishing its announcement.
	outcome := "❌ 宗门秘境结算未完成，请稍后重试；如持续失败，请联系管理员。"
	requesterNotified := false
	defer func() {
		if fallbackChatID != 0 && !requesterNotified {
			telegram.ReplyText(bot, fallbackChatID, outcome)
		}
	}()
	if !sectSecretRealmLiveRefreshMu.TryRLock() {
		outcome = "⏳ 宗门秘境正在刷新，暂时无法结算，请稍后重试。"
		return
	}
	defer sectSecretRealmLiveRefreshMu.RUnlock()
	release, ok := tryActivityEventTurn("realm:" + realmID)
	if !ok {
		outcome = "⏳ 宗门秘境正在处理中，请稍后查看 `宗门秘境排行`。"
		return
	}
	defer release()
	batchAt := time.Now()
	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("realm_id = ? AND status IN ?", realmID, []string{"active", "settling"}).
		Update("status", "settling")

	if res.Error != nil {
		return
	}
	if res.RowsAffected == 0 {
		// A scheduled settlement may finish while a manual request is queued.
		var current model.SectSecretRealmEvent
		if err := storage.DB.Where("realm_id = ?", realmID).First(&current).Error; err == nil && current.Status == "settled" {
			outcome = "✅ 宗门秘境结算完成，请发送 `宗门秘境排行` 查看结果。"
		}
		return
	}

	var event model.SectSecretRealmEvent
	if err := storage.DB.Where("realm_id = ?", realmID).First(&event).Error; err != nil {
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}
	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}

	var participants []model.SectSecretRealmParticipant
	if err := storage.DB.Where("realm_id = ?", realmID).Find(&participants).Error; err != nil {
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}

	settledAt := time.Now()
	snapshotErrors := runListeningSyncBatch(len(participants), func(i int) error {
		p := &participants[i]
		var current model.User
		if err := storage.DB.Where("telegram_id = ?", p.UserID).First(&current).Error; err != nil {
			return err
		}
		if current.Status != "active" || p.AbsUserID == "" || current.AbsUserID != p.AbsUserID {
			return nil
		}
		var membership int64
		if err := storage.DB.Model(&model.SectMember{}).Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).Count(&membership).Error; err != nil {
			return err
		}
		if membership == 0 {
			return nil
		}
		_, _, err := sectSecretRealmListeningSeconds(p, event, p.AbsUserID, batchAt)
		return err
	})
	processed := make(map[uint]bool, len(participants))
	for i := range participants {
		p := &participants[i]

		var u model.User
		if err := storage.DB.Where("telegram_id = ?", p.UserID).First(&u).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				rollbackSectSecretRealmSettlement(realmID, fmt.Errorf("SECT_SECRET_REALM_USER_READ_FAILED user=%d: %w", p.UserID, err))
				return
			}
			if err := clearSectSecretRealmParticipantComputedReward(*p, "user_not_found"); err != nil {
				rollbackSectSecretRealmSettlement(realmID, err)
				return
			}
			continue
		}
		if strings.TrimSpace(u.AbsUserID) == "" || u.Status != "active" {
			if err := clearSectSecretRealmParticipantComputedReward(*p, "abs_unbound"); err != nil {
				rollbackSectSecretRealmSettlement(realmID, err)
				return
			}
			continue
		}

		var membership int64
		if err := storage.DB.Model(&model.SectMember{}).Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).Count(&membership).Error; err != nil {
			rollbackSectSecretRealmSettlement(realmID, err)
			return
		}
		if membership == 0 || p.AbsUserID == "" || p.AbsUserID != u.AbsUserID {
			if err := clearSectSecretRealmParticipantComputedReward(*p, "membership_or_binding_changed"); err != nil {
				rollbackSectSecretRealmSettlement(realmID, err)
				return
			}
			continue
		}
		if snapshotErrors[i] != nil || !p.ListeningSnapshot.Finalized {
			rollbackSectSecretRealmSettlement(realmID, fmt.Errorf("SECT_SECRET_REALM_FINAL_SNAPSHOT_FAILED: %v", snapshotErrors[i]))
			return
		}
		seconds := p.ListeningSnapshot.Seconds
		p.MajorRealm, p.MinorRealm = sectSecretRealmCultivationSnapshot(p.UserID)
		p.FinalHours = p.BaseHours
		if total, ok := secretRealmCultivationTotal(p.UserID); ok {
			p.FinalHours = total
		}
		p.FinalRawSeconds = p.BaseRawSeconds + seconds
		detail := CalculateSectSecretRealmRawDeltaDetail(p.BaseRawSeconds, p.FinalRawSeconds, p.CreatedAt, event.StartAt, event.EndAt, settledAt)
		p.ObservedRawDeltaSeconds = detail.ObservedDeltaSeconds
		p.WallClockCapSeconds = detail.WallClockCapSeconds
		p.RawDeltaSeconds = seconds
		p.RawCapped = detail.WasCapped
		if detail.WasCapped && detail.ObservedDeltaSeconds > detail.DeltaSeconds {
			log.Printf("⚠️ 宗门秘境听书增量被墙钟封顶: realm=%s user=%d observed_seconds=%.0f cap_seconds=%.0f used_seconds=%.0f", textfmt.FormatPlainValue(realmID), p.UserID, detail.ObservedDeltaSeconds, detail.WallClockCapSeconds, detail.DeltaSeconds)
		}

		processed[p.ID] = true
	}

	eligibleParticipants := make([]model.SectSecretRealmParticipant, 0, len(participants))
	for i := range participants {
		if processed[participants[i].ID] {
			eligibleParticipants = append(eligibleParticipants, participants[i])
		}
	}

	guardian, guardianBonusPercent := sectSecretRealmGuardianForProfile(eligibleParticipants, profile)
	event.GuardianBonusPercent = guardianBonusPercent
	if guardian.UserID != 0 {
		event.GuardianUserID = guardian.UserID
		event.GuardianName = guardian.UserName
		event.GuardianMajorRealm = guardian.MajorRealm
		event.GuardianMinorRealm = guardian.MinorRealm
	} else {
		event.GuardianUserID = 0
		event.GuardianName = ""
		event.GuardianMajorRealm = 0
		event.GuardianMinorRealm = 0
	}

	rewardParticipants := make([]model.SectSecretRealmParticipant, 0, len(eligibleParticipants))
	for i := range participants {
		p := &participants[i]
		if !processed[p.ID] {
			continue
		}
		p.SuppressedHours = calculateSectSecretRealmSuppressedHoursForProfile(p.RawDeltaSeconds, profile)
		p.DeltaHours = applySectSecretRealmHourBonus(p.SuppressedHours, guardianBonusPercent)

		p.GuardianBonusPercent = guardianBonusPercent
		multiplier := SectSecretRealmRewardMultiplierForProfile(p.MajorRealm, profile)
		p.PointBonusPercent = sectSecretRealmPointRealmBonusForProfile(p.MajorRealm, profile)
		p.ContributionBonusPercent = multiplier.ContributionPercent - 100
		p.PrestigeBonusPercent = multiplier.PrestigePercent - 100
		p.RewardPoints, p.RewardContribution, p.RewardPrestige = calculateSectSecretRealmRewardsForProfile(p.DeltaHours, p.MajorRealm, profile)
		p.RewardDropItem, p.RewardDropQuantity = sectSecretRealmDropForParticipantWithProfile(event.RealmID, p.UserID, p.MajorRealm, p.DeltaHours, profile)

		res := storage.DB.Model(&model.SectSecretRealmParticipant{}).
			Where("id = ?", p.ID).
			Updates(map[string]interface{}{
				"major_realm":                p.MajorRealm,
				"minor_realm":                p.MinorRealm,
				"final_hours":                p.FinalHours,
				"final_raw_seconds":          p.FinalRawSeconds,
				"observed_raw_delta_seconds": p.ObservedRawDeltaSeconds,
				"wall_clock_cap_seconds":     p.WallClockCapSeconds,
				"raw_delta_seconds":          p.RawDeltaSeconds,
				"suppressed_hours":           p.SuppressedHours,
				"delta_hours":                p.DeltaHours,
				"raw_capped":                 p.RawCapped,
				"reward_points":              p.RewardPoints,
				"reward_contribution":        p.RewardContribution,
				"reward_prestige":            p.RewardPrestige,
				"point_bonus_percent":        p.PointBonusPercent,
				"contribution_bonus_percent": p.ContributionBonusPercent,
				"prestige_bonus_percent":     p.PrestigeBonusPercent,
				"guardian_bonus_percent":     p.GuardianBonusPercent,
				"reward_drop_item":           p.RewardDropItem,
				"reward_drop_quantity":       p.RewardDropQuantity,
			})
		if res.Error != nil {
			rollbackSectSecretRealmSettlement(realmID, res.Error)
			return
		}
		if res.RowsAffected == 0 {
			rollbackSectSecretRealmSettlement(realmID, fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_FINAL_UPDATE_MISSED"))
			return
		}
		rewardParticipants = append(rewardParticipants, *p)
	}

	event.ParticipantCount = len(participants)
	if err := grantSectSecretRealmRewards(event, rewardParticipants); err != nil {
		log.Printf("❌ 宗门秘境奖励结算失败: realm=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainError(err))
		rollbackSectSecretRealmSettlement(realmID, err)
		return
	}

	outcome = "✅ 宗门秘境结算完成，请发送 `宗门秘境排行` 查看结果。"
	requesterNotified = sendSectSecretRealmSettlement(bot, event, fallbackChatID) == fallbackChatID
}

func clearSectSecretRealmParticipantComputedReward(p model.SectSecretRealmParticipant, reason string) error {
	return clearSectSecretRealmParticipantComputedRewardInTx(storage.DB, p, reason)
}

func clearSectSecretRealmParticipantComputedRewardInTx(tx *gorm.DB, p model.SectSecretRealmParticipant, reason string) error {
	if p.ID == 0 || p.RealmID == "" {
		return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_INVALID")
	}
	res := tx.Model(&model.SectSecretRealmParticipant{}).
		Where("id = ? AND realm_id = ? AND user_id = ?", p.ID, p.RealmID, p.UserID).
		Updates(map[string]interface{}{
			"final_hours":                p.BaseHours,
			"final_raw_seconds":          p.BaseRawSeconds,
			"observed_raw_delta_seconds": 0,
			"wall_clock_cap_seconds":     0,
			"raw_delta_seconds":          0,
			"suppressed_hours":           0,
			"delta_hours":                0,
			"raw_capped":                 false,
			"reward_points":              0,
			"reward_contribution":        0,
			"reward_prestige":            0,
			"point_bonus_percent":        0,
			"contribution_bonus_percent": 0,
			"prestige_bonus_percent":     0,
			"guardian_bonus_percent":     0,
			"reward_drop_item":           "",
			"reward_drop_quantity":       0,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("SECT_SECRET_REALM_PARTICIPANT_CLEAR_REWARD_MISSED")
	}
	log.Printf("sect secret realm settlement excluded participant: realm=%s user=%d reason=%s", textfmt.FormatPlainValue(p.RealmID), p.UserID, textfmt.FormatPlainValue(reason))
	return nil
}

func rollbackSectSecretRealmSettlement(realmID string, reason error) {
	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("realm_id = ? AND status = ?", realmID, "settling").
		Update("status", "active")
	if res.Error != nil {
		log.Printf("⚠️ 宗门秘境结算回滚 active 失败: realm=%s reason=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainValue(textfmt.FormatPlainError(reason)), textfmt.FormatPlainError(res.Error))
		return
	}
	if res.RowsAffected == 0 {
		log.Printf("⚠️ 宗门秘境结算回滚 active 未命中: realm=%s reason=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainValue(textfmt.FormatPlainError(reason)))
		return
	}
	log.Printf("↩️ 宗门秘境结算已回滚 active: realm=%s reason=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainValue(textfmt.FormatPlainError(reason)))
}

func sectSecretRealmPointRateForProfile(profile SectSecretRealmProfileConfig) float64 {
	if normalizeSectSecretRealmProfileKey(profile.Key) == sectSecretRealmProfileHigh {
		return sectSecretRealmHighPointRate
	}
	return sectSecretRealmNormalPointRate
}

func sectSecretRealmPointRealmBonusForProfile(majorRealm int, profile SectSecretRealmProfileConfig) int {
	if majorRealm < 0 {
		majorRealm = 0
	}

	if normalizeSectSecretRealmProfileKey(profile.Key) == sectSecretRealmProfileHigh {
		switch {
		case majorRealm >= 5:
			return 9
		case majorRealm >= 4:
			return 7
		case majorRealm >= 3:
			return 5
		case majorRealm >= 2:
			return 3
		default:
			return 0
		}
	}

	switch {
	case majorRealm >= 5:
		return 5
	case majorRealm >= 4:
		return 4
	case majorRealm >= 3:
		return 3
	case majorRealm >= 2:
		return 2
	case majorRealm >= 1:
		return 1
	default:
		return 0
	}
}

func calculateSectSecretRealmRewardPointsForProfile(deltaHours float64, majorRealm int, profile SectSecretRealmProfileConfig) int {
	if deltaHours+0.000001 < profile.MinDeltaHours {
		return 0
	}

	points := int(math.Floor(deltaHours*sectSecretRealmPointRateForProfile(profile))) +
		sectSecretRealmPointRealmBonusForProfile(majorRealm, profile)
	if points < 1 {
		points = 1
	}
	if points > profile.MaxRewardPoints {
		points = profile.MaxRewardPoints
	}
	return points
}

func calculateSectSecretRealmRewardsForProfile(deltaHours float64, majorRealm int, profile SectSecretRealmProfileConfig) (points int, contribution int, prestige int) {
	if deltaHours+0.000001 < profile.MinDeltaHours {
		return 0, 0, 0
	}

	multiplier := SectSecretRealmRewardMultiplierForProfile(majorRealm, profile)
	points = calculateSectSecretRealmRewardPointsForProfile(deltaHours, majorRealm, profile)
	contribution = applySectSecretRealmRewardMultiplier(int(math.Floor(deltaHours*3)), multiplier.ContributionPercent)
	prestige = applySectSecretRealmRewardMultiplier(int(math.Floor(deltaHours)), multiplier.PrestigePercent)

	if contribution < 1 {
		contribution = 1
	}

	if contribution > profile.MaxContribution {
		contribution = profile.MaxContribution
	}
	if prestige > profile.MaxPrestige {
		prestige = profile.MaxPrestige
	}

	return points, contribution, prestige
}

func grantSectSecretRealmRewards(event model.SectSecretRealmEvent, participants []model.SectSecretRealmParticipant) error {
	totalDeltaHours := 0.0
	totalPoints := 0
	totalContribution := 0
	totalPrestige := 0
	totalDrops := 0
	rewardedCount := 0
	rewardedIDs := []int64{}

	return storage.DB.Transaction(func(tx *gorm.DB) error {
		// Serialize the final membership decision with leave/kick transactions.
		if err := tx.Exec("UPDATE sects SET id = id WHERE id = ?", event.SectID).Error; err != nil {
			return err
		}
		if event.GuardianUserID != 0 && event.GuardianBonusPercent > 0 {
			guardianEligible := false
			for _, p := range participants {
				if p.UserID != event.GuardianUserID {
					continue
				}
				var err error
				guardianEligible, err = activityLiveParticipantEligible(tx, p.UserID, p.AbsUserID, event.SectID)
				if err != nil {
					return err
				}
				break
			}
			if !guardianEligible {
				// All participants' rewards depend on this guardian. Retry the
				// calculation from frozen snapshots before paying anyone.
				return fmt.Errorf("SECT_SECRET_REALM_GUARDIAN_CHANGED_BEFORE_REWARD")
			}
		}
		for _, p := range participants {
			if p.IsRewarded {
				continue
			}
			var member model.SectMember
			if err := tx.First(&member, "sect_id = ? AND user_id = ?", event.SectID, p.UserID).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
				if err := clearSectSecretRealmParticipantComputedRewardInTx(tx, p, "left_sect_before_reward"); err != nil {
					return err
				}
				continue
			}
			var bound int64
			if err := tx.Model(&model.User{}).Where("telegram_id = ? AND abs_user_id = ? AND abs_user_id <> '' AND status = ?", p.UserID, p.AbsUserID, "active").Count(&bound).Error; err != nil {
				return err
			}
			if bound != 1 {
				if err := clearSectSecretRealmParticipantComputedRewardInTx(tx, p, "binding_changed_before_reward"); err != nil {
					return err
				}
				continue
			}

			if p.DeltaHours <= 0 && p.RewardPoints <= 0 && p.RewardContribution <= 0 && p.RewardPrestige <= 0 && p.RewardDropQuantity <= 0 {
				continue
			}

			res := tx.Model(&model.SectSecretRealmParticipant{}).
				Where("id = ? AND is_rewarded = ?", p.ID, false).
				Update("is_rewarded", true)

			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				continue
			}

			if p.RewardPoints > 0 {
				if err := storage.ApplyPointDeltaInTx(
					tx,
					p.UserID,
					p.RewardPoints,
					"sect_secret_realm_reward",
					fmt.Sprintf("宗门秘境【%s】奖励，新增净修为 %.1f 小时", sectSecretRealmPointDescriptionName(event.Name), p.DeltaHours),
					"sect_secret_realm",
					event.RealmID,
				); err != nil {
					return err
				}
			}

			if p.RewardContribution > 0 {
				res := tx.Model(&model.SectMember{}).
					Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).
					Updates(map[string]interface{}{
						"contribution":        gorm.Expr("contribution + ?", p.RewardContribution),
						"weekly_contribution": gorm.Expr("weekly_contribution + ?", p.RewardContribution),
					})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return fmt.Errorf("SECT_SECRET_REALM_CONTRIBUTION_REWARD_MISSED")
				}
			}

			if p.RewardPrestige > 0 {
				res := tx.Model(&model.Sect{}).
					Where("id = ?", event.SectID).
					UpdateColumn("prestige", gorm.Expr("prestige + ?", p.RewardPrestige))
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return fmt.Errorf("SECT_SECRET_REALM_PRESTIGE_REWARD_MISSED")
				}
			}

			if strings.TrimSpace(p.RewardDropItem) != "" && p.RewardDropQuantity > 0 {
				if err := GardenGrantInventoryInTx(tx, p.UserID, p.RewardDropItem, p.RewardDropQuantity); err != nil {
					return err
				}
			}

			var updatedMember model.SectMember
			if err := tx.Select("id", "contribution").
				Where("sect_id = ? AND user_id = ?", event.SectID, p.UserID).
				First(&updatedMember).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			}

			if p.RewardContribution > 0 || p.RewardPrestige > 0 {
				if err := createSectContributionLogInTx(tx, &model.SectContributionLog{
					SectID:       event.SectID,
					UserID:       p.UserID,
					Delta:        p.RewardContribution,
					Reason:       fmt.Sprintf("宗门秘境奖励：贡献 +%d，声望 +%d", p.RewardContribution, p.RewardPrestige),
					RefType:      "sect_secret_realm",
					RefID:        event.RealmID,
					BalanceAfter: updatedMember.Contribution,
				}); err != nil {
					return err
				}
			}

			totalDeltaHours += p.DeltaHours
			totalPoints += p.RewardPoints
			totalContribution += p.RewardContribution
			totalPrestige += p.RewardPrestige
			totalDrops += p.RewardDropQuantity
			rewardedCount++
			if p.RewardPoints > 0 {
				rewardedIDs = append(rewardedIDs, p.UserID)
			}
		}

		if event.ProfileKey == sectSecretRealmProfileHigh {
			if err := spiritfire.AwardInTx(tx, "realm:"+event.RealmID, rewardedIDs, false, time.Now()); err != nil {
				return err
			}
		}
		settledAt := time.Now()

		res := tx.Model(&model.SectSecretRealmEvent{}).
			Where("realm_id = ?", event.RealmID).
			Updates(map[string]interface{}{
				"status":                    "settled",
				"participant_count":         event.ParticipantCount,
				"total_delta_hours":         totalDeltaHours,
				"total_reward_points":       totalPoints,
				"total_reward_contribution": totalContribution,
				"total_reward_prestige":     totalPrestige,
				"total_reward_drops":        totalDrops,
				"guardian_user_id":          event.GuardianUserID,
				"guardian_name":             event.GuardianName,
				"guardian_major_realm":      event.GuardianMajorRealm,
				"guardian_minor_realm":      event.GuardianMinorRealm,
				"guardian_bonus_percent":    event.GuardianBonusPercent,
				"settled_at":                &settledAt,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("SECT_SECRET_REALM_EVENT_SETTLE_MISSED")
		}
		return nil
	})
}

// sendSectSecretRealmSettlement returns the chat notified successfully, or zero.
func sendSectSecretRealmSettlement(bot *tgbotapi.BotAPI, event model.SectSecretRealmEvent, fallbackChatID int64) int64 {
	var sect model.Sect
	if err := storage.DB.Where("id = ?", event.SectID).First(&sect).Error; err != nil {
		log.Printf("⚠️ 宗门秘境结算公告读取宗门失败: realm=%s sect=%d err=%s", textfmt.FormatPlainValue(event.RealmID), event.SectID, textfmt.FormatPlainError(err))
	}

	participants, participantsErr := sectSecretRealmTopParticipants(event.RealmID, 10)
	if participantsErr != nil {
		log.Printf("⚠️ 宗门秘境结算排行读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(participantsErr))
	}

	var rankText strings.Builder
	if participantsErr != nil {
		rankText.WriteString("排行读取失败，请稍后发送 <code>宗门秘境排行</code> 查看。\n")
	} else if len(participants) == 0 {
		rankText.WriteString("本次暂无有效参与记录。\n")
	} else {
		for i, p := range participants {
			dropText := sectSecretRealmDropHTML(p.RewardDropItem, p.RewardDropQuantity)
			rankText.WriteString(fmt.Sprintf(
				"%d. %s %s 新增 <code>%.1f</code> 小时，积分 +<code>%d</code>，贡献 +<code>%d</code>，声望 +<code>%d</code>，境界加成：积分 +<code>%d</code>，贡献/声望 +<code>%d/%d%%</code>，护道 +<code>%d%%</code>，掉落 %s\n",
				i+1,
				textfmt.TelegramNameHTML(p.UserID, p.UserName),
				sectSecretRealmRealmHTML(p.MajorRealm, p.MinorRealm),
				p.DeltaHours,
				p.RewardPoints,
				p.RewardContribution,
				p.RewardPrestige,
				p.PointBonusPercent,
				p.ContributionBonusPercent,
				p.PrestigeBonusPercent,
				p.GuardianBonusPercent,
				dropText,
			))
		}
	}

	var updatedEvent model.SectSecretRealmEvent
	if err := storage.DB.Where("realm_id = ?", event.RealmID).First(&updatedEvent).Error; err != nil {
		log.Printf("⚠️ 宗门秘境结算公告读取事件失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		updatedEvent = event
	}
	profile, err := sectSecretRealmProfileFromSnapshotChecked(updatedEvent.ProfileKey, updatedEvent.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境结算公告配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		return 0
	}
	guardianText := sectSecretRealmGuardianSummaryHTML(updatedEvent)

	notice := fmt.Sprintf(
		"🏯 <b>【宗门秘境结算】</b> 🏯\n\n"+
			"宗门：<b>%s</b>\n"+
			"秘境：<b>%s</b>\n"+
			"档位：<code>%s</code>\n"+
			"%s"+
			"参与人数：<code>%d</code>\n"+
			"累计新增净修为：<code>%.1f</code> 小时\n\n"+
			"发放积分：<code>%d</code>\n"+
			"发放贡献：<code>%d</code>\n"+
			"发放声望：<code>%d</code>\n"+
			"发放掉落：<code>%d</code> 件\n\n"+
			"🏆 <b>秘境排行 Top 10</b>\n%s",
		html.EscapeString(sect.Name),
		html.EscapeString(updatedEvent.Name),
		html.EscapeString(profile.Name),
		guardianText,
		updatedEvent.ParticipantCount,
		updatedEvent.TotalDeltaHours,
		updatedEvent.TotalRewardPoints,
		updatedEvent.TotalRewardContribution,
		updatedEvent.TotalRewardPrestige,
		updatedEvent.TotalRewardDrops,
		rankText.String(),
	)

	targetChatID := config.AppConfig.NoticeGroupID
	if targetChatID == 0 {
		targetChatID = fallbackChatID
	}
	if targetChatID != 0 {
		msg := telegram.NewHTMLMessage(targetChatID, notice)
		if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
			log.Printf("宗门秘境结算公告发送失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatTelegramSendError(err))
			return 0
		}
		return targetChatID
	}
	return 0
}

func renderSectSecretRealmLiveBoard(event model.SectSecretRealmEvent) string {
	var sect model.Sect
	if err := storage.DB.Where("id = ?", event.SectID).First(&sect).Error; err != nil {
		log.Printf("⚠️ 宗门秘境实时榜读取宗门失败: realm=%s sect=%d err=%s", textfmt.FormatPlainValue(event.RealmID), event.SectID, textfmt.FormatPlainError(err))
	}

	participants, participantsErr := sectSecretRealmTopParticipants(event.RealmID, 10)
	if participantsErr != nil {
		log.Printf("⚠️ 宗门秘境实时榜排行读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(participantsErr))
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境实时榜配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		return "❌ 秘境配置快照读取失败，请联系管理员处理。"
	}
	statusText := "进行中"
	if event.Status == "settling" {
		statusText = "结算中"
	} else if event.Status == "settled" {
		statusText = "已结算"
	}
	remaining := int(time.Until(event.EndAt).Minutes())
	if remaining < 0 {
		remaining = 0
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf(
		"🏯 <b>宗门秘境实时榜</b>\n\n宗门：<b>%s</b>\n秘境：<b>%s</b>\n档位：<code>%s</code>\n状态：<code>%s</code>\n剩余：<code>%d</code> 分钟\n参与人数：<code>%d</code>\n累计秘境净修为：<code>%.2f</code> 小时\n预计奖励：积分 +<code>%d</code> / 贡献 +<code>%d</code> / 声望 +<code>%d</code>\n%s\n",
		html.EscapeString(sect.Name),
		html.EscapeString(event.Name),
		html.EscapeString(profile.Name),
		statusText,
		remaining,
		event.ParticipantCount,
		event.TotalDeltaHours,
		event.TotalRewardPoints,
		event.TotalRewardContribution,
		event.TotalRewardPrestige,
		sectSecretRealmGuardianSummaryHTML(event),
	))

	if participantsErr != nil {
		b.WriteString("排行读取失败，请稍后发送 <code>宗门秘境排行</code> 查看。\n")
	} else if len(participants) == 0 {
		b.WriteString("暂无道友进入秘境。\n")
	} else {
		b.WriteString("🏆 <b>实时排行 Top 10</b>\n")
		for i, p := range participants {
			b.WriteString(fmt.Sprintf(
				"%d. %s %s 秘境净修为 <code>%.2f</code>h，实听 <code>%.0f</code>分，预计积分 +<code>%d</code>\n",
				i+1,
				textfmt.TelegramNameHTML(p.UserID, p.UserName),
				sectSecretRealmRealmHTML(p.MajorRealm, p.MinorRealm),
				p.DeltaHours,
				p.RawDeltaSeconds/60,
				p.RewardPoints,
			))
		}
	}

	b.WriteString(sectSecretRealmLiveRefreshNotice(event))
	return b.String()
}

func sectSecretRealmTopParticipants(realmID string, limit int) ([]model.SectSecretRealmParticipant, error) {
	var participants []model.SectSecretRealmParticipant
	if strings.TrimSpace(realmID) == "" {
		return participants, fmt.Errorf("SECT_SECRET_REALM_ID_EMPTY")
	}
	query := storage.DB.Where("realm_id = ?", realmID).Order(sectSecretRealmRankOrder)
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&participants).Error; err != nil {
		return nil, err
	}
	names := storage.LoadGroupNames(storage.DB, participants, func(participant model.SectSecretRealmParticipant) int64 { return participant.UserID })
	for index := range participants {
		participant := &participants[index]
		participant.UserName = names.Or(participant.UserID, participant.UserName)
	}
	return participants, nil
}

func ensureSectSecretRealmLiveBoard(bot *tgbotapi.BotAPI, event model.SectSecretRealmEvent) {
	if bot == nil || event.RealmID == "" {
		return
	}
	realmID := event.RealmID
	if telegram.EnqueueTelegramAsync(telegram.TelegramAsyncJob{
		Kind:        "sect_secret_realm_live_board",
		DedupeKey:   "sect_secret_realm_live_board:" + realmID,
		Priority:    telegram.TelegramAsyncPriorityLow,
		MaxAttempts: 1,
		Send: func() error {
			return ensureSectSecretRealmLiveBoardSync(bot, realmID)
		},
	}) {
		return
	}

	log.Printf("⚠️ 宗门秘境实时榜异步入队失败，改为同步刷新: realm=%s", textfmt.FormatPlainValue(realmID))
	if err := ensureSectSecretRealmLiveBoardSync(bot, realmID); err != nil {
		log.Printf("⚠️ 宗门秘境实时榜同步刷新失败: realm=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatTelegramSendError(err))
	}
}

func ensureSectSecretRealmLiveBoardSync(bot *tgbotapi.BotAPI, realmID string) error {
	if bot == nil || realmID == "" {
		return nil
	}
	var event model.SectSecretRealmEvent
	if err := storage.DB.Where("realm_id = ?", realmID).First(&event).Error; err != nil {
		log.Printf("⚠️ 宗门秘境实时榜读取事件失败: realm=%s err=%s", textfmt.FormatPlainValue(realmID), textfmt.FormatPlainError(err))
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	targetChatID := event.ChatID
	if targetChatID == 0 {
		targetChatID = config.AppConfig.NoticeGroupID
	}
	if targetChatID == 0 {
		return nil
	}

	text := renderSectSecretRealmLiveBoard(event)
	if event.BoardChatID != 0 && event.BoardMessageID != 0 {
		edit := tgbotapi.NewEditMessageText(event.BoardChatID, event.BoardMessageID, text)
		edit.ParseMode = tgbotapi.ModeHTML
		if _, err := bot.Send(telegram.PrepareCopyable(edit)); err == nil {
			return nil
		} else if telegram.IsTelegramMessageNotModifiedError(err) {
			return nil
		} else if !telegram.IsTelegramMessageUnavailableForEdit(err) {
			log.Printf("⚠️ 宗门秘境实时榜编辑失败，保留原消息: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatTelegramSendError(err))
			return err
		} else {
			log.Printf("⚠️ 宗门秘境实时榜编辑失败，将重发: realm=%s chat=%d message=%d err=%s", textfmt.FormatPlainValue(event.RealmID), event.BoardChatID, event.BoardMessageID, textfmt.FormatTelegramSendError(err))
		}
	}

	msg := telegram.NewHTMLMessage(targetChatID, text)
	sentMsg, err := telegram.SendNoAutoDelete(bot, msg)
	if err != nil {
		log.Printf("⚠️ 宗门秘境实时榜发送失败: realm=%s chat=%d err=%s", textfmt.FormatPlainValue(event.RealmID), targetChatID, textfmt.FormatTelegramSendError(err))
		return err
	}

	res := storage.DB.Model(&model.SectSecretRealmEvent{}).
		Where("realm_id = ?", event.RealmID).
		Updates(map[string]interface{}{
			"board_chat_id":    sentMsg.Chat.ID,
			"board_message_id": sentMsg.MessageID,
		})
	err = res.Error
	if res.Error != nil {
		log.Printf("⚠️ 宗门秘境实时榜消息ID记录失败: realm=%s chat=%d message=%d err=%s", textfmt.FormatPlainValue(event.RealmID), sentMsg.Chat.ID, sentMsg.MessageID, textfmt.FormatPlainError(err))
	}
	if res.Error == nil && res.RowsAffected == 0 {
		log.Printf("sect secret realm live board message id record missed: realm=%s chat=%d message=%d", textfmt.FormatPlainValue(event.RealmID), sentMsg.Chat.ID, sentMsg.MessageID)
	}
	return nil
}

func handleSectSecretRealmRank(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "排行", err)
		return
	}

	event, realmErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, time.Now())
	if realmErr != nil && !errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		log.Printf("⚠️ 宗门秘境排行活动读取失败: sect=%d user=%d err=%s", member.SectID, userID, textfmt.FormatPlainError(realmErr))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境排行暂时读取失败，请稍后重试。")
		return
	}
	if errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		telegram.ReplyText(bot, chatID, "📜 当前宗门暂无秘境记录。")
		return
	}

	participants, err := sectSecretRealmTopParticipants(event.RealmID, 10)
	if err != nil {
		log.Printf("⚠️ 宗门秘境排行读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境排行暂时读取失败，请稍后重试。")
		return
	}

	if len(participants) == 0 {
		telegram.ReplyText(bot, chatID, "📜 当前秘境暂无参与者。"+sectSecretRealmLiveRefreshNotice(event))
		return
	}

	var b strings.Builder
	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境排行配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 秘境配置快照读取失败，请联系管理员处理。")
		return
	}
	b.WriteString(fmt.Sprintf("🏆 <b>宗门秘境排行 · %s</b>\n档位：<code>%s</code>\n\n", html.EscapeString(event.Name), html.EscapeString(profile.Name)))

	for i, p := range participants {
		dropText := sectSecretRealmDropHTML(p.RewardDropItem, p.RewardDropQuantity)
		b.WriteString(fmt.Sprintf(
			"%d. %s %s 新增：<code>%.1f</code> 小时，积分 +<code>%d</code>，贡献 +<code>%d</code>，声望 +<code>%d</code>，掉落 %s\n",
			i+1,
			textfmt.TelegramNameHTML(p.UserID, p.UserName),
			sectSecretRealmRealmHTML(p.MajorRealm, p.MinorRealm),
			p.DeltaHours,
			p.RewardPoints,
			p.RewardContribution,
			p.RewardPrestige,
			dropText,
		))
	}

	b.WriteString(sectSecretRealmLiveRefreshNotice(event))
	telegram.ReplyHTML(bot, chatID, b.String())
}

func handleSectSecretRealmDetail(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, args []string) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	var member model.SectMember
	if err := storage.DB.Where("user_id = ?", userID).First(&member).Error; err != nil {
		replySectSecretRealmMemberReadFailure(bot, chatID, userID, "明细", err)
		return
	}

	targetUserID := userID
	if len(args) > 0 {
		if !canOperateSectSecretRealm(member.Role) && !storage.IsSuperAdmin(userID) {
			telegram.ReplyText(bot, chatID, "❌ 只有宗主、长老或超级管理员可以查看他人秘境明细。")
			return
		}
		parsed, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
		if err != nil || parsed <= 0 {
			telegram.ReplyHTML(bot, chatID, "❌ 用法：<code>宗门秘境明细</code> 或 <code>宗门秘境明细 用户ID</code>")
			return
		}
		targetUserID = parsed
	}

	event, realmErr := getActiveOrLatestSectSecretRealmChecked(member.SectID, time.Now())
	if realmErr != nil && !errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		log.Printf("⚠️ 宗门秘境明细活动读取失败: sect=%d user=%d target=%d err=%s", member.SectID, userID, targetUserID, textfmt.FormatPlainError(realmErr))
		telegram.ReplyText(bot, chatID, "📜 宗门秘境明细暂时读取失败，请稍后重试。")
		return
	}
	if errors.Is(realmErr, storage.ErrSectSecretRealmNotActive) {
		telegram.ReplyText(bot, chatID, "📜 当前宗门暂无秘境记录。")
		return
	}

	var participant model.SectSecretRealmParticipant
	if err := storage.DB.Where("realm_id = ? AND user_id = ?", event.RealmID, targetUserID).First(&participant).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if status, found, statusErr := activityEntryStatus(activityEntryRealm, event.RealmID, targetUserID, msg.From); statusErr == nil && found {
				telegram.ReplyTextToMessage(bot, msg, status)
				return
			}
			telegram.ReplyText(bot, chatID, "📜 未找到该道友在本次秘境中的参与记录。")
		} else {
			log.Printf("⚠️ 宗门秘境明细参与记录读取失败: realm=%s user=%d target=%d err=%s", textfmt.FormatPlainValue(event.RealmID), userID, targetUserID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "📜 宗门秘境明细暂时读取失败，请稍后重试。")
		}
		return
	}

	profile, err := sectSecretRealmProfileFromSnapshotChecked(event.ProfileKey, event.ConfigSnapshot)
	if err != nil {
		log.Printf("宗门秘境明细配置快照读取失败: realm=%s err=%s", textfmt.FormatPlainValue(event.RealmID), textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 秘境配置快照读取失败，请联系管理员处理。")
		return
	}
	capText := "否"
	if participant.RawCapped {
		capText = "是"
	}
	dropText := sectSecretRealmDropHTML(participant.RewardDropItem, participant.RewardDropQuantity)
	baselineText := "旧记录未保存日基线"
	if participant.ListeningSnapshot.BaselineDay != "" {
		baselineText = fmt.Sprintf("%s，%.2f 小时", participant.ListeningSnapshot.BaselineDay, participant.ListeningSnapshot.BaselineSeconds/3600)
	}
	var name string
	if participant.UserID == userID {
		name = storage.GroupNameWithFallback(msg.From, participant.UserName)
	} else {
		name = storage.GroupNameIn(storage.DB, participant.UserID, participant.UserName)
	}
	telegram.ReplyHTML(bot, chatID, fmt.Sprintf(
		"📜 <b>宗门秘境明细 · %s</b>\n\n"+
			"道友：%s\n"+
			"境界：%s\n"+
			"档位：<code>%s</code>\n"+
			"状态：<code>%s</code>\n\n"+
			"有效听书基线：%s\n"+
			"观测增量：<code>%.2f</code> 小时\n"+
			"墙钟上限：<code>%.2f</code> 小时\n"+
			"是否封顶：<code>%s</code>\n"+
			"采用增量：<code>%.2f</code> 小时\n"+
			"秘境压制后：<code>%.2f</code> 小时\n"+
			"护道加成：<code>%d%%</code>\n"+
			"最终秘境净修为：<code>%.2f</code> 小时\n\n"+
			"积分 +<code>%d</code>，贡献 +<code>%d</code>，声望 +<code>%d</code>，掉落 %s%s",
		html.EscapeString(event.Name),
		textfmt.TelegramNameHTML(participant.UserID, name),
		sectSecretRealmRealmHTML(participant.MajorRealm, participant.MinorRealm),
		html.EscapeString(profile.Name),
		html.EscapeString(event.Status),
		html.EscapeString(baselineText),
		participant.ObservedRawDeltaSeconds/3600,
		participant.WallClockCapSeconds/3600,
		capText,
		participant.RawDeltaSeconds/3600,
		participant.SuppressedHours,
		participant.GuardianBonusPercent,
		participant.DeltaHours,
		participant.RewardPoints,
		participant.RewardContribution,
		participant.RewardPrestige,
		dropText,
		activityListeningSnapshotNotice(participant.ListeningSnapshot)+sectSecretRealmLiveRefreshNotice(event),
	))
}

// freshSectSecretRealmSnapshotFromLocalDailyStats 复用宗门任务路径的 10 分钟新鲜度口径
// （dailyListeningABSFetchMinInterval），用本地每日统计汇总出与 ABS 直读同语义的快照。
func freshSectSecretRealmSnapshotFromLocalDailyStats(absUserID string) (sectSecretRealmListeningSnapshot, bool) {
	if storage.DB == nil || strings.TrimSpace(absUserID) == "" {
		return sectSecretRealmListeningSnapshot{}, false
	}
	var u model.User
	if err := storage.DB.Select("telegram_id", "abs_user_id").Where("abs_user_id = ?", absUserID).First(&u).Error; err != nil {
		return sectSecretRealmListeningSnapshot{}, false
	}
	now := time.Now()
	var stats []model.DailyListeningStat
	if err := storage.DB.Where("user_id = ? AND abs_user_id = ? AND day_key IN ?", u.TelegramID, absUserID,
		[]string{SectDayKey(now), SectDayKey(now.In(storage.DailyOperationsLocation).AddDate(0, 0, -1))}).
		Find(&stats).Error; err != nil {
		return sectSecretRealmListeningSnapshot{}, false
	}
	fresh := false
	for _, stat := range stats {
		if listeningTimestampFresh(stat.LastFetchedAt, now, dailyListeningABSFetchMinInterval) {
			fresh = true
			break
		}
	}
	if !fresh {
		return sectSecretRealmListeningSnapshot{}, false
	}
	_, okHours := syncCultivationFromDailyListeningStatsAt(u.TelegramID, now)
	effectiveHours, totalOK := secretRealmCultivationTotal(u.TelegramID)
	if !okHours || !totalOK {
		return sectSecretRealmListeningSnapshot{}, false
	}
	daySeconds := 0.0
	for _, stat := range stats {
		if stat.DayKey == SectDayKey(now) {
			daySeconds = dailyListeningCreditSeconds(stat.DayKey, stat.CappedSeconds, now)
		}
	}
	return sectSecretRealmListeningSnapshot{
		EffectiveHours: effectiveHours,
		DayKey:         SectDayKey(now), DaySeconds: daySeconds, FetchedAt: now,
	}, true
}

func fetchSectSecretRealmListeningSnapshotFromABS(absUserID string) (sectSecretRealmListeningSnapshot, error) {
	// The statistics request and its validated write form one operation with
	// respect to full batches; never carry an old response across a batch wait.
	if !listeningRefreshMu.TryRLock() {
		return sectSecretRealmListeningSnapshot{}, ErrListeningNotFresh
	}
	defer listeningRefreshMu.RUnlock()
	sample, err := sampleListeningDay(listeningDaySampleRequest{
		AbsUserID: absUserID, NotBefore: time.Now(), Priority: listeningRequestEntry, QueueWait: listeningQueryWait,
	})
	if err != nil {
		return sectSecretRealmListeningSnapshot{}, err
	}
	day, seconds, fetchedAt, observedAt := sample.Day, sample.Seconds, sample.RequestedAt, sample.CompletedAt
	effectiveHours := 0.0
	if storage.DB != nil {
		var u model.User
		readErr := storage.DB.Select("telegram_id", "abs_user_id").Where("abs_user_id = ?", absUserID).First(&u).Error
		if readErr == nil {
			credited, err := recordCurrentListeningDay(u.TelegramID, absUserID, seconds, fetchedAt)
			if err == nil {
				// 秘境基线使用落库的累计净修为。
				// The official source write already settled all changed days atomically.
				syncedEffectiveHours, ok := secretRealmCultivationTotal(u.TelegramID)
				if !ok {
					return sectSecretRealmListeningSnapshot{}, storage.ErrDailyListeningStatsReadFailed
				}
				effectiveHours = syncedEffectiveHours
			} else {
				return sectSecretRealmListeningSnapshot{}, fmt.Errorf("record secret realm listening stats: %w", err)
			}
			return sectSecretRealmListeningSnapshot{
				EffectiveHours: effectiveHours,
				DayKey:         day, DaySeconds: credited[day], FetchedAt: observedAt,
			}, nil
		}
		return sectSecretRealmListeningSnapshot{}, fmt.Errorf("read secret realm user: %w", readErr)
	}

	if SectDayKey(observedAt) != day {
		return sectSecretRealmListeningSnapshot{}, ErrListeningNotFresh
	}
	credited := dailyListeningCreditSeconds(day, seconds, observedAt)
	return sectSecretRealmListeningSnapshot{
		EffectiveHours: calculateSectEffectiveHoursFromSeconds(credited),
		DayKey:         day, DaySeconds: credited, FetchedAt: observedAt,
	}, nil
}

// Secret-realm snapshots must reject broken retreat evidence, even though ordinary
// settlement deliberately freezes an affected component. Read the settled profile
// and validate evidence in one snapshot without reconstructing historical days.
func secretRealmCultivationTotal(userID int64) (float64, bool) {
	var total float64
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var profile model.Cultivation
		if err := tx.Where("user_id = ?", userID).First(&profile).Error; err != nil {
			return err
		}
		var retreats []model.SectCaveRetreat
		if err := tx.Select("listening_evidence_json").Where("user_id = ? AND start_at <= ?", userID, time.Now()).Find(&retreats).Error; err != nil {
			return err
		}
		for _, retreat := range retreats {
			if err := validateSectRetreatListening(retreat); err != nil {
				return err
			}
		}
		total = profile.TotalAudioTime
		return nil
	})
	return total, err == nil
}
