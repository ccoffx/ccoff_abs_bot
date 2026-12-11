package game

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf16"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestSectMemberAndContributionPagesFitWithLongNicknames(t *testing.T) {
	setupListeningAbuseScheduleDB(t)
	nickname, err := storage.NormalizeNickname(strings.Repeat("&"+strings.Repeat("\u0301", 21)+"🪐", 8))
	contributionMust(t, err)
	members := make([]model.SectMember, sectMemberListPageSize)
	users := make([]model.User, len(members))
	rankRows := make([]sectContributionRankRow, 20)
	for index := range members {
		userID := int64(index + 1)
		users[index] = model.User{TelegramID: userID, Username: fmt.Sprintf("login_%d", userID), Nickname: nickname}
		members[index] = model.SectMember{UserID: userID, UserName: "旧昵称", Contribution: 35000 - index}
		if index < len(rankRows) {
			rankRows[index] = sectContributionRankRow{UserID: userID, UserName: "旧昵称", TotalContribution: 45000 - index, WeeklyContribution: 25000 - index}
		}
	}
	contributionMust(t, storage.DB.Create(&users).Error)
	sect := model.Sect{Name: "测试<&>宗门"}
	tags := regexp.MustCompile(`<[^>]+>`)
	for _, test := range []struct {
		title string
		text  string
		count int
		value int
	}{
		{"宗门成员", formatSectMemberListPageWithMax(sect, members, len(members), 1, "45"), len(members), 35000},
		{"总贡献排行", formatSectContributionRank(sect, rankRows, false), len(rankRows), 45000},
		{"本周贡献排行", formatSectContributionRank(sect, rankRows, true), len(rankRows), 25000},
	} {
		t.Run(test.title, func(t *testing.T) {
			visible := html.UnescapeString(tags.ReplaceAllString(test.text, ""))
			if length := len(utf16.Encode([]rune(visible))); length > 4096 {
				t.Fatalf("message exceeds Telegram limit: %d UTF-16 units", length)
			}
			if !strings.Contains(visible, sect.Name+" "+test.title) || !strings.Contains(visible, "…") || strings.Contains(visible, "旧昵称") {
				t.Fatal("page header or shortened current nicknames are incorrect")
			}
			for rank := 1; rank <= test.count; rank++ {
				row := fmt.Sprintf("\n%d. <a href=\"tg://user?id=%d\">", rank, rank)
				if !strings.Contains(test.text, row) || !strings.Contains(test.text, fmt.Sprintf("<code>%d</code>", test.value-rank+1)) {
					t.Fatalf("missing rank, identity link or contribution for rank %d", rank)
				}
			}
		})
	}
}

func TestSectMembersSendAndPageKeyboard(t *testing.T) {
	for _, count := range []int{1, 30, 31} {
		t.Run(fmt.Sprintf("members=%d", count), func(t *testing.T) {
			setupListeningAbuseScheduleDB(t)
			if err := storage.DB.AutoMigrate(&model.Sect{}, &model.SectMember{}, &model.SectTechnology{}, &model.Cultivation{}); err != nil {
				t.Fatal(err)
			}
			sect := model.Sect{Name: "测试宗门", OwnerID: 1, Level: 3, MemberCount: count}
			if err := storage.DB.Create(&sect).Error; err != nil {
				t.Fatal(err)
			}
			for id := 1; id <= count; id++ {
				member := model.SectMember{SectID: int64(sect.ID), UserID: int64(id), UserName: fmt.Sprintf("成员%d", id), Role: sectRoleMember}
				if err := storage.DB.Create(&member).Error; err != nil {
					t.Fatal(err)
				}
			}

			var sends, edits atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
				if method == "getMe" {
					fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"first_name":"test"}}`)
					return
				}
				if method == "answerCallbackQuery" {
					fmt.Fprint(w, `{"ok":true,"result":true}`)
					return
				}
				if err := r.ParseForm(); err != nil {
					t.Error(err)
					return
				}
				var markup struct {
					InlineKeyboard [][]tgbotapi.InlineKeyboardButton `json:"inline_keyboard"`
				}
				if err := json.Unmarshal([]byte(r.Form.Get("reply_markup")), &markup); err != nil || markup.InlineKeyboard == nil {
					t.Errorf("Telegram requires an array for inline_keyboard: markup=%s err=%v", r.Form.Get("reply_markup"), err)
					fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Field inline_keyboard must be of type Array"}`)
					return
				}
				if count <= sectMemberListPageSize {
					if len(markup.InlineKeyboard) != 0 {
						t.Errorf("single-page list has pagination buttons: %+v", markup)
					}
				} else {
					want := sectMemberPageCallbackPrefix + "2"
					if method == "editMessageText" {
						want = sectMemberPageCallbackPrefix + "1"
					}
					if len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 1 || markup.InlineKeyboard[0][0].CallbackData == nil || *markup.InlineKeyboard[0][0].CallbackData != want {
						t.Errorf("incorrect pagination buttons: %+v, want %s", markup, want)
					}
				}
				if method == "sendMessage" {
					sends.Add(1)
				} else if method == "editMessageText" {
					edits.Add(1)
				} else {
					t.Errorf("unexpected Telegram method: %s", method)
				}
				fmt.Fprint(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
			}))
			t.Cleanup(server.Close)
			bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			msg := &tgbotapi.Message{MessageID: 42, From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: 1, Type: "private"}}
			if !HandleSectCommand(bot, msg, "宗门成员") {
				t.Fatal("member command was not handled")
			}
			// An old page-2 button must also work after membership drops to one page.
			cb := &tgbotapi.CallbackQuery{ID: "page", From: msg.From, Message: msg, Data: sectMemberPageCallbackPrefix + "2"}
			if !HandleSectMemberPageCallback(bot, cb) {
				t.Fatal("member page callback was not handled")
			}
			if sends.Load() != 1 || edits.Load() != 1 {
				t.Fatalf("member list was not delivered: sends=%d edits=%d", sends.Load(), edits.Load())
			}
		})
	}
}
