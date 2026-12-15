package market

import (
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	marketplaceStatusActive           = "active"
	marketplaceStatusClosed           = "closed"
	marketplaceStatusReview           = "review"
	marketplaceSecretAvailable        = "available"
	marketplaceSecretSold             = "sold"
	marketplaceSecretClosed           = "closed"
	marketplaceTypeSecret             = "secret"
	marketplaceTypeInventory          = "inventory"
	marketplaceSecretSourceThirdParty = "third_party"
	marketplaceSecretSourceBotInvite  = "bot_invite"
	marketplaceSecretSourceBotRenew   = "bot_renew"
	marketplaceDisputeOpen            = "open"
	marketplaceDisputeClosed          = "closed"

	marketplaceMinSecretListingNameLen    = 2
	marketplaceMaxNameLen                 = 40
	marketplaceMaxSecretLen               = 200
	marketplaceMaxSecretsPerPost          = 50
	marketplaceMaxPrice                   = 100000
	marketplaceMaxInventoryUnits          = 1000
	marketplaceMaxBuyQuantity             = 50
	marketplaceFeePercent                 = 5
	marketplaceMinOriginalValuePercent    = 85
	marketplaceMaxOriginalValuePercent    = 115
	marketplaceConfirmPrice               = 1000
	marketplaceMinUnitPrice               = 1
	marketplaceMinDisputeReasonLen        = 3
	marketplaceMaxDisputeReasonLen        = 200
	marketplaceDisplayNameMaxLen          = 60
	marketplaceDisplayPreviewMaxLen       = 80
	marketplaceMaxFilterLen               = 40
	marketplaceSecretListingMinMajorRealm = 2
	marketplaceListingTTL                 = 48 * time.Hour
	marketplaceExpirySweepInterval        = 1 * time.Minute
	marketplaceExpirySweepBatchSize       = 50

	marketplaceSecretListingNameRequirementText = "2-40 个字，且不能包含换行、制表符、其他控制字符或 Unicode 行/段分隔符"
	marketplaceInventoryItemNameRequirementText = "1-40 个字，且不能包含换行、制表符、其他控制字符或 Unicode 行/段分隔符"
)

var (
	marketplacePrefixedCard = regexp.MustCompile(`R[0-9]+-[0-9a-fA-F]{16}|YQM-[0-9a-fA-F]{12}`)
	marketplaceInviteHexRun = regexp.MustCompile(`[0-9a-fA-F]{16,}`)
)

type marketplaceCardLookup struct {
	hashes   []string
	previews map[string]struct{}
	prefixes map[string]int
	unmasked bool
}

func loadMarketplaceCardLookup(db *gorm.DB, text string) (marketplaceCardLookup, error) {
	var lookup marketplaceCardLookup
	runes := []rune(text)
	fragments := make(map[string]struct{})
	for _, size := range []int{2, 4} {
		for start := 0; start+size <= len(runes); start++ {
			fragments[string(runes[start:start+size])] = struct{}{}
		}
	}
	values := make([]string, 0, len(fragments))
	for fragment := range fragments {
		values = append(values, fragment)
	}
	rows, err := storage.LookupMarketplaceCardPreviews(db, values)
	if err != nil {
		return lookup, err
	}
	lookup.hashes = make([]string, 0, len(rows))
	lookup.previews = make(map[string]struct{}, len(rows))
	lookup.prefixes = make(map[string]int)
	for _, row := range rows {
		lookup.hashes = append(lookup.hashes, row.CodeHash)
		lookup.previews[row.CodePreview] = struct{}{}
		switch utf8.RuneCountInString(row.Prefix) {
		case 2:
			lookup.prefixes[row.Prefix] = 10
		case 4:
			lookup.prefixes[row.Prefix] = marketplaceMaxSecretLen
		case 0:
			lookup.unmasked = lookup.unmasked || row.CodePreview != "****"
		}
	}
	return lookup, nil
}

func (lookup marketplaceCardLookup) maxCandidateRunes(text string) int {
	if lookup.unmasked {
		return marketplaceMaxSecretLen
	}
	limit := 0
	if _, short := lookup.previews["****"]; short {
		limit = 4
	}
	index := 0
	for offset := range text {
		if index == 2 {
			limit = max(limit, lookup.prefixes[text[:offset]])
		}
		if index == 4 {
			return max(limit, lookup.prefixes[text[:offset]])
		}
		index++
	}
	return limit
}

func (lookup marketplaceCardLookup) matchesPreview(candidate string) bool {
	if lookup.unmasked {
		return true
	}
	_, ok := lookup.previews[security.MaskSecret(candidate)]
	return ok
}

func scanMarketplaceCardSpans(line string, lookup marketplaceCardLookup, matches func(string) bool) bool {
	type boundary struct {
		byteOffset int
		runeOffset int
		canStart   bool
		canEnd     bool
	}
	const punctuation = ":：,，.。;；!?！？、()（）[]【】{}<>《》〈〉「」『』\"'“”‘’`_*~|"
	const (
		word = iota
		space
		symbol
		han
	)
	boundaries := []boundary{{canStart: true}}
	previousKind, runeOffset := word, 0
	for offset, r := range line {
		kind := word
		switch {
		case unicode.IsSpace(r):
			kind = space
		case strings.ContainsRune(punctuation, r):
			kind = symbol
		case unicode.Is(unicode.Han, r):
			kind = han
		}
		if offset != 0 && (kind != previousKind || kind == symbol) {
			boundaries = append(boundaries, boundary{offset, runeOffset, kind != space, previousKind != space})
		}
		previousKind = kind
		runeOffset++
	}
	boundaries = append(boundaries, boundary{byteOffset: len(line), runeOffset: runeOffset, canEnd: true})
	// Preserve spaces inside legacy codes and skip starts that match no preview.
	for i, start := range boundaries {
		if !start.canStart {
			continue
		}
		limit := lookup.maxCandidateRunes(line[start.byteOffset:])
		for _, end := range boundaries[i+1:] {
			if end.runeOffset-start.runeOffset > limit {
				break
			}
			if end.canEnd && matches(line[start.byteOffset:end.byteOffset]) {
				return true
			}
		}
	}
	return false
}

func containsMarketplaceCard(text string, entities []tgbotapi.MessageEntity) bool {
	trimmed := strings.TrimSpace(text)
	db := storage.DB
	if db == nil || trimmed == "" || security.GetSensitivePepper() == "" {
		return false
	}

	// Short messages have few possible cards. Probe their full hashes without
	// loading records that lack a searchable preview.
	if utf8.RuneCountInString(trimmed) <= 4 {
		candidates := make(map[string]struct{})
		scanMarketplaceCardCandidates(text, entities, marketplaceCardLookup{unmasked: true}, func(candidate string) bool {
			if validMarketplaceSecretCode(candidate) {
				candidates[candidate] = struct{}{}
			}
			return false
		})
		hashes := make([]string, 0, len(candidates))
		for candidate := range candidates {
			hashes = append(hashes, security.HashSensitiveToken(candidate))
		}
		found, err := storage.HasMarketplaceCardAtRisk(db, hashes)
		if err != nil {
			log.Printf("⚠️ 群聊卡密检查失败: %s", textfmt.FormatPlainError(err))
		}
		return found
	}

	lookup, err := loadMarketplaceCardLookup(db, text)
	if err != nil {
		log.Printf("⚠️ 群聊卡密检查失败: %s", textfmt.FormatPlainError(err))
		return false
	}
	if len(lookup.hashes) == 0 {
		return false
	}
	matchesHash := security.NewSensitiveTokenMatcher(lookup.hashes)
	checked := make(map[string]struct{})
	return scanMarketplaceCardCandidates(text, entities, lookup, func(candidate string) bool {
		if _, seen := checked[candidate]; seen || !lookup.matchesPreview(candidate) {
			return false
		}
		// Deduplicate common fragments without retaining a long message's entire scan.
		if len(checked) < 4096 {
			checked[candidate] = struct{}{}
		}
		return matchesHash(candidate) && validMarketplaceSecretCode(candidate)
	})
}

func scanMarketplaceCardCandidates(text string, entities []tgbotapi.MessageEntity, lookup marketplaceCardLookup, check func(string) bool) bool {
	matches := func(candidate string) bool {
		for candidate = strings.TrimSpace(candidate); ; candidate = strings.TrimSpace(candidate[1 : len(candidate)-1]) {
			if check(candidate) {
				return true
			}
			if len(candidate) <= 2 || !strings.ContainsRune("_*~|", rune(candidate[0])) || candidate[0] != candidate[len(candidate)-1] {
				return false
			}
		}
	}
	var units []uint16
	for _, entity := range entities {
		if !entity.IsCode() && !entity.IsPre() {
			continue
		}
		if units == nil {
			units = utf16.Encode([]rune(text))
		}
		start := entity.Offset
		if start < 0 || start > len(units) || entity.Length <= 0 || entity.Length > len(units)-start {
			continue
		}
		value := string(utf16.Decode(units[start : start+entity.Length]))
		for _, line := range strings.Split(value, "\n") {
			if matches(line) {
				return true
			}
		}
	}
	for _, code := range marketplacePrefixedCard.FindAllString(text, -1) {
		if matches(code) {
			return true
		}
	}
	// A copied invite code can be adjacent to other hexadecimal characters.
	const inviteCodeLength = 16
	for _, run := range marketplaceInviteHexRun.FindAllString(text, -1) {
		for start := 0; start+inviteCodeLength <= len(run); start++ {
			if matches(run[start : start+inviteCodeLength]) {
				return true
			}
		}
	}
	// Codes already stored in the database need not match today's generator formats.
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if matches(line) || scanMarketplaceCardSpans(line, lookup, matches) {
			return true
		}
	}
	return false
}

func HandleMisplacedMarketplaceCard(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) bool {
	if msg == nil || msg.Chat == nil || msg.Chat.IsPrivate() || session == nil || !strings.HasPrefix(session.GetStep(), "WAITING_MARKET_") {
		return false
	}
	if !containsMarketplaceCard(msg.Text, msg.Entities) && !containsMarketplaceCard(msg.Caption, msg.CaptionEntities) {
		return false
	}
	telegram.QueueGroupMessageDeletion(msg)
	telegram.SendPlainText(bot, msg.Chat.ID, "请回到私聊发送卡密。")
	return true
}
