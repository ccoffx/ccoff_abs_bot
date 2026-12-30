package activity

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
)

func acceptDuel(tx *gorm.DB, r *model.ArenaRound, players []model.ArenaEntry, now time.Time) (string, error) {
	// Recheck both players before debiting either wallet.
	for _, p := range players {
		_, err := arenaPlayer(tx, p.UserID, p.UserName, r.Cost, now)
		if errors.Is(err, arenaPoor) || errors.Is(err, arenaIneligible) {
			reason := "一方资格或余额不足，已取消，双方未扣分。"
			return reason, finishArena(tx, r, arenaCancelled, reason)
		}
		if err != nil {
			return "", err
		}
	}
	for _, p := range players {
		if err := arenaPoints(tx, *r, p, -r.Cost, "cost"); err != nil {
			return "", err
		}
	}
	r.Status = arenaPlaying
	r.ExpiresAt = now.Add(arenaWindow)
	return fmt.Sprintf("双方各扣 %d 积分，请秘密布招。", r.Cost), saveArena(tx, r)
}

func moves(p model.ArenaEntry) [3]int { return [3]int{p.First, p.Second, 100 - p.First - p.Second} }

func showMoves(p model.ArenaEntry) string {
	if p.First < 0 {
		return "请选择第一招投入，每格 10 点，共 100 点。"
	}
	if p.Second < 0 {
		return fmt.Sprintf("第一招 %d，剩余 %d。请选择第二招。", p.First, 100-p.First)
	}
	m := moves(p)
	label := "请确认出招"
	if p.Confirmed {
		label = "已锁定"
	}
	return fmt.Sprintf("你的三招为 %d / %d / %d，%s。", m[0], m[1], m[2], label)
}

// Pick uniformly among the 66 valid triples, or complete a partial first move.
func completeMoves(p *model.ArenaEntry) error {
	if p.First < 0 {
		k, err := security.RandomIntRange(0, 65)
		if err != nil {
			return err
		}
		for i := 0; i <= 10; i++ {
			if k < 11-i {
				p.First, p.Second = i*10, k*10
				return nil
			}
			k -= 11 - i
		}
	}
	if p.Second < 0 {
		n, err := security.RandomIntRange(0, (100-p.First)/10)
		if err != nil {
			return err
		}
		p.Second = n * 10
	}
	return nil
}

func duelAction(tx *gorm.DB, r *model.ArenaRound, id int64, action string, now time.Time) (string, error) {
	players, err := arenaEntries(tx, r.ID)
	if err != nil {
		return "", err
	}
	if len(players) != 2 {
		return "", arenaInvalid
	}
	me := 0
	if players[1].UserID == id {
		me = 1
	} else if players[0].UserID != id {
		return "", arenaHint("仅限本局双方操作。")
	}
	if r.Status == arenaOpen {
		if me != 1 {
			return "", arenaHint("请等待对方应战。")
		}
		switch action {
		case "accept":
			return acceptDuel(tx, r, players, now)
		case "decline":
			return "已拒绝，双方未扣分。", finishArena(tx, r, arenaCancelled, "对方已拒绝，双方未扣分。")
		default:
			return "", arenaInvalid
		}
	}
	if r.Status != arenaPlaying {
		return "", arenaExpired
	}
	p := &players[me]
	if action == "view" {
		return showMoves(*p), nil
	}
	if p.Confirmed {
		return "", arenaHint("已确认出招，无法修改。")
	}
	switch action {
	case "reset":
		p.First, p.Second = -1, -1
	case "random":
		p.First, p.Second = -1, -1
		if err = completeMoves(p); err != nil {
			return "", err
		}
	case "confirm":
		if p.Second < 0 {
			return "", arenaHint("请先选完前两招。")
		}
		p.Confirmed = true
		if players[1-me].Confirmed {
			r.ExpiresAt = now
		}
		if err = saveArena(tx, r); err != nil {
			return "", err
		}
	default:
		v, err := strconv.Atoi(action)
		if err != nil || v < 0 || v > 100 || v%10 != 0 {
			return "", arenaInvalid
		}
		switch {
		case p.First < 0:
			p.First = v
		case p.Second >= 0:
			return "", arenaHint("已分配完毕，请确认出招或重置。")
		case v > 100-p.First:
			return "", arenaHint(fmt.Sprintf("剩余 %d 点，请重新选择第二招。", 100-p.First))
		default:
			p.Second = v
		}
	}
	return showMoves(*p), tx.Save(p).Error
}

func resolveDuel(r *model.ArenaRound, players []model.ArenaEntry, now time.Time) error {
	if len(players) != 2 {
		return arenaInvalid
	}
	for i := range players {
		p := &players[i]
		if !p.Confirmed {
			if err := completeMoves(p); err != nil {
				return err
			}
			p.Auto, p.Confirmed = true, true
		}
		p.Score = 0
	}
	a, b := moves(players[0]), moves(players[1])
	for i := range a {
		if a[i] > b[i] {
			players[0].Score++
		} else if a[i] < b[i] {
			players[1].Score++
		}
	}
	winner := 0
	r.Reason = ""
	switch {
	case players[1].Score > players[0].Score:
		winner = 1
	case players[1].Score == players[0].Score:
		if r.Stage < 3 {
			r.Reason = fmt.Sprintf("上一轮 %d 比 %d 平局，免费加赛。", players[0].Score, players[1].Score)
			r.Stage++
			r.Status = arenaPlaying
			r.ExpiresAt = now.Add(arenaWindow)
			for i := range players {
				p := &players[i]
				p.First, p.Second, p.Score = -1, -1, 0
				p.Confirmed, p.Auto = false, false
			}
			return nil
		}
		n, err := security.RandomIntRange(0, 1)
		if err != nil {
			return err
		}
		winner = n
		r.Reason = "连续三轮平局，天命决胜，双方胜率各 50%。"
	}
	r.PoolPoints = 2 * r.Cost / 10
	players[winner].Reward = 2*r.Cost - r.PoolPoints
	return nil
}
