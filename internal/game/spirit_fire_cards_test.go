package game

import (
	"strings"
	"testing"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/spiritfire"
)

func TestFireSeekingPanelButtons(t *testing.T) {
	for _, test := range []struct {
		left   int
		pool   int64
		points int
		want   []string
		notice string
	}{
		{10, 22, 1000, []string{"寻缘 1 次 · 100 积分", "寻缘 10 次 · 1000 积分"}, ""},
		{9, 22, 1000, []string{"寻缘 1 次 · 100 积分", "寻缘 9 次 · 900 积分"}, ""},
		{1, 22, 1000, []string{"寻缘 1 次 · 100 积分"}, ""},
		{9, 22, 350, []string{"寻缘 1 次 · 100 积分", "寻缘 3 次 · 300 积分"}, "还差 550 积分"},
		{9, 22, 100, []string{"寻缘 1 次 · 100 积分"}, "最多可寻缘 1 次"},
		{9, 22, 99, nil, "单次寻缘还差 1 积分"},
		{0, 22, 0, nil, "今日次数已用完"},
		{9, 0, 0, nil, "奖池已空"},
	} {
		text, keys := renderFireSeekingStatus(fireSeekingStatus{drawsLeft: test.left, unowned: test.pool, points: test.points, total: 22, eligible: true})
		var labels []string
		var hasScrolls bool
		for _, row := range keys.InlineKeyboard {
			for _, button := range row {
				if len(*button.CallbackData) > 64 {
					t.Fatalf("callback too long: %s", *button.CallbackData)
				}
				if strings.HasPrefix(*button.CallbackData, "sf:draw:") {
					labels = append(labels, button.Text)
				}
				hasScrolls = hasScrolls || *button.CallbackData == "sf:scrolls"
			}
		}
		if strings.Join(labels, "|") != strings.Join(test.want, "|") || !hasScrolls || !strings.Contains(text, test.notice) {
			t.Fatalf("quota %d / pool %d / points %d: labels=%v, text=%s", test.left, test.pool, test.points, labels, text)
		}
	}
}

func TestFireReceiptEscapesRewardName(t *testing.T) {
	quote := model.SpiritFireQuote{Action: "seek", Quantity: 9, ResultJSON: spiritfire.Encode(spiritfire.SeekingResult{
		Count: 1, Points: 100, Fragments: 1, Fires: []model.SpiritFire{{ID: 19, Name: "<炎>&"}},
	})}
	text, fires, err := formatSeekingReceipt(quote, true)
	if err != nil || len(fires) != 1 || !strings.Contains(text, "&lt;炎&gt;&amp;") || !strings.Contains(text, "其余抽数未执行") {
		t.Fatalf("unexpected receipt: %s, %v, %v", text, fires, err)
	}
}
