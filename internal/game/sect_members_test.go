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
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestSectMemberAndContributionPagesFitWithLongNicknames(t *testing.T) {
	setupListeningAbuseScheduleDB(t)
	nickname, err := storage.NormalizeNickname(strings.Repeat("&"+strings.Repeat("\u0301", 21)+"🪐", 8))
	contributionMust(t, err)
	members := make([]model.SectMember, sectMemberListPageSize)
	users := make([]model.User, len(members))
	rankRows := make([]sectContributionRankRow, len(members))
	for index := range members {
		userID := int64(index + 1)
		users[index] = model.User{TelegramID: userID, Username: fmt.Sprintf("login_%d", userID), Nickname: nickname}
		members[index] = model.SectMember{UserID: userID, UserName: "旧昵称", Contribution: 35000 - index}
		rankRows[index] = sectContributionRankRow{UserID: userID, UserName: "旧昵称", TotalContribution: 45000 - index, WeeklyContribution: 25000 - index}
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
		{"总贡献排行", formatSectContributionRank(sect, rankRows, false, 1).text, len(rankRows), 45000},
		{"本周贡献排行", formatSectContributionRank(sect, rankRows, true, 1).text, len(rankRows), 25000},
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
				prefix := textfmt.RankPrefix(rank)
				if test.title == "宗门成员" {
					prefix = fmt.Sprintf("%d. ", rank)
				}
				row := fmt.Sprintf("\n%s<a href=\"tg://user?id=%d\">", prefix, rank)
				if !strings.Contains(test.text, row) || !strings.Contains(test.text, "<b>"+textfmt.Number(test.value-rank+1)+"</b>") {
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
					pages := sectMemberListTotalPages(count)
					if len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != pages {
						t.Errorf("incorrect pagination buttons: %+v", markup)
					} else {
						for i, button := range markup.InlineKeyboard[0] {
							want := fmt.Sprintf("%s%d:%d", sectMemberPageCallbackPrefix, sect.ID, i+1)
							if button.CallbackData == nil || *button.CallbackData != want {
								t.Errorf("incorrect page button %d", i)
							}
						}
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

func TestSectBoardPagesStayInOriginalSect(t *testing.T) {
	setupListeningAbuseScheduleDB(t)
	db := storage.DB
	contributionMust(t, db.AutoMigrate(&model.Sect{}, &model.SectMember{}, &model.SectShopContributionTotal{}, &model.SectTechnology{}, &model.Cultivation{}))
	sect := model.Sect{Name: "测试宗门", OwnerID: 12}
	contributionMust(t, db.Create(&sect).Error)
	for i := 1; i <= 12; i++ {
		role := sectRoleMember
		if i == 11 {
			role = SectRoleElder
		}
		if i == 12 {
			role = SectRoleOwner
		}
		contributionMust(t, db.Create(&model.SectMember{SectID: int64(sect.ID), UserID: int64(i), Role: role, Contribution: 20 - i, WeeklyContribution: i}).Error)
	}
	contributionMust(t, db.Create(&model.SectMember{SectID: int64(sect.ID) + 1, UserID: 13, Role: sectRoleMember}).Error)
	_, members, total, _, err := loadSectMemberListPage(int64(sect.ID), 1)
	if err != nil || len(members) != 10 || total != 12 || members[0].UserID != 12 || members[1].UserID != 11 || members[2].UserID != 1 {
		t.Fatal(members, err)
	}
	bot, requests := secretRealmQueryRequests(t)
	for _, test := range []struct {
		prefix string
		first  int
	}{
		{sectMemberPageCallbackPrefix, 9}, {weeklyPagePrefix, 2}, {contributionPagePrefix, 11},
	} {
		cb := &tgbotapi.CallbackQuery{ID: "page", Data: fmt.Sprintf("%s%d:2", test.prefix, sect.ID), From: &tgbotapi.User{ID: 13}, Message: &tgbotapi.Message{MessageID: 1, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}}}
		before := len(requests())
		if !HandleSectMemberPageCallback(bot, cb) {
			t.Fatal("callback not handled")
		}
		got := requests()[before:]
		if len(got) != 1 || got[0].Get("callback_query_id") != "page" || got[0].Get("message_id") != "" {
			t.Fatal("another sect edited board", got)
		}
		cb.From.ID = 1
		before = len(requests())
		HandleSectMemberPageCallback(bot, cb)
		got = requests()[before:]
		if len(got) != 2 || got[0].Get("message_id") != "1" || !strings.Contains(got[0].Get("text"), fmt.Sprintf("tg://user?id=%d\"", test.first)) || !strings.Contains(got[0].Get("text"), "第 2/2 页") {
			t.Fatal("wrong second page", got)
		}
	}
}
