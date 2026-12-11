package storage

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/rivo/uniseg"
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
			(unicode.Is(unicode.Cf, char) && char != '\u200c' && char != '\u200d' && (char < '\U000e0020' || char > '\U000e007f')) ||
			char == '\u034f' || char == '\u115f' || char == '\u1160' || char == '\u17b4' || char == '\u17b5' || char == '\u3164' || char == '\uffa0' || char == '\u2800' {
			return "", ErrInvalidNickname
		}
	}
	name := strings.TrimSpace(raw)
	clusters := uniseg.NewGraphemes(name)
	count := 0
	for clusters.Next() {
		count++
		if count > 16 || uniseg.StringWidth(clusters.Str()) == 0 {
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

func NicknameQuote(user model.User, name string) (int, error) {
	if name == user.Nickname || (user.Nickname == "" && name == user.GroupDisplayLabel()) {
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
	if db == nil || userID == 0 {
		return fallback
	}
	var user model.User
	if db.Select("nickname", "display_name").Where("telegram_id = ?", userID).Take(&user).Error == nil {
		if user.Nickname != "" || fallback == "" {
			return user.GroupDisplayLabel()
		}
	}
	return fallback
}

func GroupName(user *tgbotapi.User) string {
	fallback := textfmt.GetTelegramDisplayName(user)
	if user == nil {
		return fallback
	}
	return GroupNameIn(DB, user.ID, fallback)
}

type GroupNicknames map[int64]string

func (names GroupNicknames) Or(userID int64, fallback string) string {
	if name := names[userID]; name != "" {
		return name
	}
	return fallback
}

func LoadGroupNicknames[Entry any](db *gorm.DB, entries []Entry, userID func(Entry) int64) GroupNicknames {
	names := make(GroupNicknames)
	if db == nil || len(entries) == 0 {
		return names
	}
	ids := make([]int64, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, userID(entry))
	}
	var users []model.User
	if db.Select("telegram_id", "nickname").Where("telegram_id IN ? AND nickname <> ''", ids).Find(&users).Error == nil {
		for _, user := range users {
			names[user.TelegramID] = user.Nickname
		}
	}
	return names
}
