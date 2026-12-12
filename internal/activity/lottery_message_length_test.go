package activity

import (
	"fmt"
	"html"
	"strings"
	"testing"
	"unicode/utf16"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestLargeLotteryResultFitsTelegramAndRetainsClaimInstructions(t *testing.T) {
	winners := make([]lotteryDrawWinnerInfo, 100)
	for i := range winners {
		winners[i] = lotteryDrawWinnerInfo{UserID: int64(6000000000 + i), UserName: strings.Repeat("😀", 40), PrizeType: lotteryPrizeManual, DisplayName: strings.Repeat("礼&", 16)}
	}
	activity := model.LotteryActivity{Title: "大型抽奖<&"}
	msg := lotteryResultBody(nil, activity, 100, 100, winners)
	text := msg.Text
	if n := len(utf16.Encode([]rune(text))); n > 4096 {
		t.Fatalf("result too long for Telegram: %d UTF-16 units", n)
	}
	if !strings.Contains(text, "领取奖励") || !strings.Contains(text, "24 小时") || !strings.Contains(text, "100") {
		t.Fatal("summary lost activity/claim information")
	}
	const visibleWinners = 29
	if len(msg.Entities) != visibleWinners || len(msg.Entities) != strings.Count(text, " - ") {
		t.Fatalf("unexpected number of linked winner rows: %d", len(msg.Entities))
	}
	linkedHTML := renderLotteryResult(activity, 100, 100, winners, nil, true).Text
	if decoded := html.UnescapeString(lotteryNameAnchor.ReplaceAllString(linkedHTML, "")); decoded != text {
		t.Fatal("HTML and plain summaries must include the same visible winner rows")
	}
}

func TestLotterySummaryMeasuresRenderedBackticks(t *testing.T) {
	const header = "中奖者：\n"
	const footer = "\n领奖方式"
	prize := "发送 `领取`" + strings.Repeat("礼", 62)
	var lines []string
	for i := 1; i <= 100; i++ {
		lines = append(lines, fmt.Sprintf("%d. 道友 - %s\n", i, prize))
	}
	summary := lotterySummaryBody(header, lines, footer, false)
	rendered := summary.Text
	count := strings.Count(rendered, " - ")
	if count == 0 || count >= len(lines) || len(utf16.Encode([]rune(rendered))) > 3800 {
		t.Fatalf("unexpected fit: %d results, %d display units", count, len(utf16.Encode([]rune(rendered))))
	}
	next := header + strings.Join(lines[:count+1], "") + fmt.Sprintf("…其余 %d 项未在公告中展示。\n", len(lines)-count-1) + footer
	proposed, _ := telegram.RenderPlainText(next, true)
	if units := len(utf16.Encode([]rune(proposed))); units <= 3800 {
		t.Fatalf("the next row still fits in %d display units", units)
	}
}

func TestLotterySummaryKeepsLinksWithinTelegramEntityLimit(t *testing.T) {
	const userBase = 6000000000
	const nickname = "中奖道友🪐"
	for _, linkedHTML := range []bool{false, true} {
		lines := make([]string, 0, 125)
		wantRows := 50
		for i := 1; i <= 125; i++ {
			id := int64(userBase + i)
			if linkedHTML {
				wantRows = 100
				lines = append(lines, fmt.Sprintf("%d. %s - 1 积分\n", i, textfmt.TelegramNameHTML(id, nickname)))
			} else {
				lines = append(lines, fmt.Sprintf("%d. %s - 发送 `领取`\n", i, textfmt.TelegramNameMention(id, nickname, textfmt.TelegramNameMaxUTF16)))
			}
		}
		body := lotterySummaryBody("🏆 中奖者：\n", lines, "\n领奖方式", linkedHTML)
		if count := strings.Count(body.Text, " - "); count != wantRows {
			t.Fatalf("HTML=%t: got %d rows, want %d", linkedHTML, count, wantRows)
		}
		if !strings.Contains(body.Text, fmt.Sprintf("…其余 %d 项", len(lines)-wantRows)) {
			t.Fatalf("HTML=%t: omitted count is missing", linkedHTML)
		}
		lastWinnerID := int64(userBase + wantRows)
		if linkedHTML {
			if strings.Count(body.Text, `<a href=`) != 100 || !strings.Contains(body.Text, textfmt.TelegramNameHTML(lastWinnerID, nickname)) {
				t.Fatal("HTML lost the last displayed winner's link")
			}
			continue
		}
		if len(body.Entities) != 100 {
			t.Fatalf("got %d entities, want 100", len(body.Entities))
		}
		lastMention := body.Entities[len(body.Entities)-2]
		units := utf16.Encode([]rune(body.Text))
		if lastMention.Type != "text_mention" || lastMention.User == nil || lastMention.User.ID != lastWinnerID ||
			string(utf16.Decode(units[lastMention.Offset:lastMention.Offset+lastMention.Length])) != nickname {
			t.Fatalf("last displayed winner has an invalid link: %+v", lastMention)
		}
	}
}

func TestLotterySummaryKeepsPrizeFormattingWithinEachRow(t *testing.T) {
	body := lotterySummaryBody("", []string{"发送 `甲\n", "乙`\n"}, "", false)
	message := tgbotapi.NewMessage(1, body.Text)
	message.Entities = body.Entities
	prepared := telegram.PrepareCopyable(message).(tgbotapi.MessageConfig)
	if prepared.Text != "发送 `甲\n乙`\n" || len(prepared.Entities) != 0 {
		t.Fatalf("separate prize labels were combined into a code span: %+v", prepared)
	}
}

func BenchmarkLotterySummaryBody(b *testing.B) {
	lines := make([]string, 0, 300)
	for i := 1; i <= 300; i++ {
		name := textfmt.TelegramNameMention(6000000000+int64(i), "中奖道友", textfmt.TelegramNameMaxUTF16)
		lines = append(lines, fmt.Sprintf("%d. %s - 1 积分\n", i, name))
	}
	for b.Loop() {
		lotterySummaryBody("中奖者：\n", lines, "\n领奖方式", false)
	}
}

func TestLargeLotteryChannelIntroFitsTelegram(t *testing.T) {
	db := setupLotteryDB(t)
	if err := db.AutoMigrate(&model.AnnouncementDelivery{}); err != nil {
		t.Fatal(err)
	}
	a := model.LotteryActivity{Title: "大型抽奖", Mode: lotteryModeCount, Status: lotteryStatusActive, ParticipantLimit: 100, AnnounceIsChannel: true, AnnounceChatID: -100200}
	if err := db.Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if err := db.Create(&model.LotteryPrize{ActivityID: a.ID, PrizeType: lotteryPrizeManual, DisplayName: fmt.Sprintf("%d%s", i, strings.Repeat("😀", 70)), Quantity: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := queueLotteryIntro(db, a); err != nil {
		t.Fatal(err)
	}
	var delivery model.AnnouncementDelivery
	if err := db.First(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if n := len(utf16.Encode([]rune(delivery.Text))); n > 4096 {
		t.Fatalf("intro too long for Telegram: %d UTF-16 units", n)
	}
	if !strings.Contains(delivery.Text, "参与抽奖") {
		t.Fatal("summary lost entry instructions")
	}
}
