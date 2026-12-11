package storage

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/clipperhouse/uax29/v2/graphemes"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/rivo/uniseg"
	"golang.org/x/text/secure/precis"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/textfmt"
)

const NicknameChangePrice = 10

var (
	ErrInvalidNickname   = errors.New("请输入 1–16 个可见字符，不要包含换行或不可见控制字符。")
	ErrNicknameTooLong   = errors.New("昵称包含过多组合字符，请缩短后重试。")
	ErrNicknameUnchanged = errors.New("昵称没有变化。")
	ErrNicknameStale     = errors.New("昵称档案已变更，请重新预览。")
)

func NormalizeNickname(raw string) (string, error) {
	if !utf8.ValidString(raw) || len(raw) > 1024 {
		return "", ErrInvalidNickname
	}
	for _, char := range raw {
		if unicode.IsControl(char) || unicode.Is(unicode.Zl, char) || unicode.Is(unicode.Zp, char) ||
			(unicode.Is(unicode.Cf, char) && !isNicknameJoiner(char) && !isEmojiTag(char)) ||
			char == '\u034f' || char == '\u115f' || char == '\u1160' || char == '\u17b4' || char == '\u17b5' || char == '\u3164' || char == '\uffa0' || char == '\u2800' {
			return "", ErrInvalidNickname
		}
	}
	name := cleanNicknameControls(raw, false)
	clusters := graphemes.FromString(name)
	count := 0
	for clusters.Next() {
		count++
		if count > 16 || uniseg.StringWidth(clusters.Value()) == 0 {
			return "", ErrInvalidNickname
		}
	}
	if count == 0 {
		return "", ErrInvalidNickname
	}
	if len(utf16.Encode([]rune(name))) > textfmt.TelegramNameMaxUTF16 {
		return "", ErrNicknameTooLong
	}
	return name, nil
}

func isNicknameJoiner(char rune) bool {
	return char == '\u200c' || char == '\u200d'
}

func isEmojiTag(char rune) bool {
	return char >= '\U000e0020' && char <= '\U000e007f'
}

func cleanNicknameControls(name string, ignoreDefaultStyle bool) string {
	name = strings.TrimSpace(filterNicknameVariationSelectors(name, ignoreDefaultStyle))
	if !strings.ContainsFunc(name, func(char rune) bool { return isNicknameJoiner(char) || isEmojiTag(char) }) {
		return name
	}
	var cleaned strings.Builder
	clusters := graphemes.FromString(name)
	for clusters.Next() {
		cluster := clusters.Value()
		start := clusters.Start()
		// Only standardized subdivision flags use emoji tag sequences.
		for _, flag := range [...]string{
			"🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f", // England
			"🏴\U000e0067\U000e0062\U000e0073\U000e0063\U000e0074\U000e007f", // Scotland
			"🏴\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f", // Wales
		} {
			if rest, ok := strings.CutPrefix(cluster, flag); ok {
				cleaned.WriteString(flag)
				cluster, start = rest, start+len(flag)
				break
			}
		}
		for offset, char := range cluster {
			if isEmojiTag(char) {
				continue
			}
			if isNicknameJoiner(char) {
				end := offset + utf8.RuneLen(char)
				next, _ := utf8.DecodeRuneInString(cluster[end:])
				// Emoji and Indic graphemes can contain a ZWJ between visible characters.
				joinsGrapheme := char == '\u200d' && offset > 0 && end < len(cluster) &&
					!unicode.IsMark(next) && uniseg.StringWidth(string(next)) > 0
				if !joinsGrapheme && !nicknameTextJoiner(name[:start+offset], char, name[start+end:]) {
					continue
				}
			}
			cleaned.WriteRune(char)
		}
	}
	return strings.TrimSpace(cleaned.String())
}

func nicknameTextJoiner(before string, joiner rune, after string) bool {
	// Check the surrounding letters and marks using the Unicode join-control rules.
	left := strings.TrimRightFunc(before, unicode.IsMark)
	right := strings.TrimLeftFunc(after, unicode.IsMark)
	prev, prevSize := utf8.DecodeLastRuneInString(left)
	next, nextSize := utf8.DecodeRuneInString(right)
	if !unicode.IsLetter(prev) {
		return false
	}
	context := before[len(left)-prevSize:] + string(joiner)
	if unicode.IsLetter(next) {
		context += after[:len(after)-len(right)+nextSize]
	}
	// The virama rule also applies at the end of a word, as in legacy Malayalam chillus.
	_, err := precis.OpaqueString.String(context)
	return err == nil
}

// These legacy consonant + virama + ZWJ spellings have corresponding atomic chillus.
var malayalamChilluComparison = strings.NewReplacer(
	"\u0d23\u0d4d\u200d", "\u0d7a",
	"\u0d28\u0d4d\u200d", "\u0d7b",
	"\u0d30\u0d4d\u200d", "\u0d7c",
	"\u0d32\u0d4d\u200d", "\u0d7d",
	"\u0d33\u0d4d\u200d", "\u0d7e",
	"\u0d15\u0d4d\u200d", "\u0d7f",
)

func nicknameComparisonKey(name string) string {
	name = malayalamChilluComparison.Replace(cleanNicknameControls(name, true))
	// Preserve the glyph distinction before NFC folds compatibility ideographs to their bases.
	return norm.NFC.String(expandNicknameCompatibilityIdeographs(name))
}

func NicknameQuote(user model.User, name string) (int, error) {
	canonical := nicknameComparisonKey(name)
	if canonical == nicknameComparisonKey(user.Nickname) ||
		(user.Nickname == "" && canonical == nicknameComparisonKey(user.GroupDisplayLabel())) {
		return 0, ErrNicknameUnchanged
	}
	if name != "" && user.NicknameChanged {
		return NicknameChangePrice, nil
	}
	return 0, nil
}

func ApplyNickname(db *gorm.DB, userID int64, profileID, version uint, name string, expectedPrice int) error {
	if name != "" {
		var err error
		name, err = NormalizeNickname(name)
		if err != nil {
			return err
		}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var user model.User
		if err := tx.Where("telegram_id = ?", userID).First(&user).Error; err != nil {
			return err
		}
		if user.ID != profileID || user.NicknameVersion != version {
			return ErrNicknameStale
		}
		price, err := NicknameQuote(user, name)
		if err != nil {
			return err
		}
		if price != expectedPrice {
			return ErrNicknameStale
		}
		result := tx.Model(&model.User{}).Where("id = ? AND telegram_id = ? AND nickname_version = ?", profileID, userID, version).
			Updates(map[string]any{"nickname": name, "nickname_changed": user.NicknameChanged || name != "", "nickname_version": version + 1})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrNicknameStale
		}
		return ApplyPointDeltaInTx(tx, userID, -price, "nickname_change", "修改群内昵称", "nickname", strconv.FormatUint(uint64(version+1), 10))
	})
}

func GroupNameIn(db *gorm.DB, userID int64, fallback string) string {
	return loadGroupProfile(db, userID).GroupDisplayLabelOr(fallback)
}

func GroupName(user *tgbotapi.User) string {
	return GroupNameWithFallback(user, "")
}

func GroupNameWithFallback(user *tgbotapi.User, fallback string) string {
	if user == nil {
		return (model.User{}).GroupDisplayLabelOr(fallback)
	}
	return GroupNameFromTelegram(DB, user.ID, textfmt.GetTelegramDisplayName(user), fallback)
}

// GroupNameFromTelegram uses a Telegram name observed by the current operation before the cached default.
func GroupNameFromTelegram(db *gorm.DB, userID int64, telegramName, fallback string) string {
	profile := loadGroupProfile(db, userID)
	savedName := profile.GroupDisplayLabelOr(fallback)
	profile.DisplayName = telegramName
	return profile.GroupDisplayLabelOr(savedName)
}

func loadGroupProfile(db *gorm.DB, userID int64) model.User {
	user := model.User{TelegramID: userID}
	if db != nil && userID != 0 {
		db.Select("nickname", "display_name").Where("telegram_id = ?", userID).Find(&user)
	}
	return user
}

type GroupNames map[int64]model.User

func (names GroupNames) Or(userID int64, fallback string) string {
	user := names[userID]
	user.TelegramID = userID
	return user.GroupDisplayLabelOr(fallback)
}

func LoadGroupNames[Entry any](db *gorm.DB, entries []Entry, userID func(Entry) int64) GroupNames {
	names, _ := LoadGroupNamesChecked(db, entries, userID)
	return names
}

// LoadGroupNamesChecked distinguishes an unavailable lookup from missing profiles.
func LoadGroupNamesChecked[Entry any](db *gorm.DB, entries []Entry, userID func(Entry) int64) (GroupNames, error) {
	names := make(GroupNames)
	if db == nil || len(entries) == 0 {
		return names, nil
	}
	ids := make([]int64, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, userID(entry))
	}
	var users []model.User
	if err := db.Select("telegram_id", "nickname", "display_name").Where("telegram_id IN ?", ids).Find(&users).Error; err != nil {
		return names, err
	}
	for _, user := range users {
		names[user.TelegramID] = user
	}
	return names, nil
}
