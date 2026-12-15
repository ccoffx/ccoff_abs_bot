package game

import (
	"fmt"
	"hash/fnv"
	"html"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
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
