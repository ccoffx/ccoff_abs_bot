package activity

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	fate            = "fate"
	duel            = "duel"
	arenaPublishing = "publishing"
	arenaOpen       = "open"
	arenaPlaying    = "playing"
	arenaPaying     = "paying"
	arenaClosed     = "closed"
	arenaCancelled  = "cancelled"
	arenaWindow     = time.Minute
)

type arenaHint string

func (e arenaHint) Error() string { return string(e) }

const (
	arenaInvalid    arenaHint = "请使用本群原面板，本次操作无效。"
	arenaExpired    arenaHint = "本阶段已结束，请查看最新面板。"
	arenaIneligible arenaHint = "仅限斗师及以上、已绑定有效正式听书账号的玩家参加。"
	arenaPoor       arenaHint = "参与者积分不足，本次未扣分。"
	arenaDuplicate  arenaHint = "你已参与本局，不会重复扣分。"
	arenaBusy       arenaHint = "有一方已有斗法或待处理的邀请。"
	arenaStake      arenaHint = "请回复对手消息发送「斗法」或「斗法 10」，可选 5、10、15、20 积分。"
)

func arenaPlayer(tx *gorm.DB, id int64, fallback string, cost int, now time.Time) (model.ArenaEntry, error) {
	var u model.User
	var p model.ArenaEntry
	err := tx.Where("telegram_id = ?", id).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return p, arenaIneligible
	}
	if err != nil {
		return p, err
	}
	ok, err := storage.UserHasUsableLocalAbsAccountTxAt(tx, u, now)
	if err != nil {
		return p, err
	}
	if !ok || !storage.IsFormalAccount(u) {
		return p, arenaIneligible
	}
	var cul model.Cultivation
	err = tx.Where("user_id = ?", id).First(&cul).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && cul.MajorRealm < 2) {
		return p, arenaIneligible
	}
	if err != nil {
		return p, err
	}
	if u.Points < cost {
		return p, arenaPoor
	}
	p.UserID = id
	p.UserName = textfmt.TelegramNameText(u.GroupDisplayLabelOr(fallback), 24)
	p.First, p.Second = -1, -1
	return p, nil
}

func arenaEntries(tx *gorm.DB, id uint) ([]model.ArenaEntry, error) {
	var players []model.ArenaEntry
	err := tx.Where("round_id = ?", id).Order("id").Find(&players).Error
	return players, err
}

func createArena(chat int64, cost int, initiator, opponent model.ArenaEntry, now time.Time) (model.ArenaRound, error) {
	var r model.ArenaRound
	if chat >= 0 || initiator.UserID <= 0 || initiator.UserID == opponent.UserID || opponent.UserID < 0 {
		return r, arenaInvalid
	}
	if cost < 5 || cost > 20 || cost%5 != 0 || (opponent.UserID == 0 && cost != 5) {
		return r, arenaStake
	}
	err := storage.RetrySQLiteTransaction(storage.DB, func(tx *gorm.DB) error {
		r = model.ArenaRound{ChatID: chat, Cost: cost, CreatedAt: now, Status: arenaPublishing, ExpiresAt: now.Add(arenaWindow), Stage: 1}
		if opponent.UserID == 0 {
			// Opening a draw does not enter or charge its host.
			if _, err := arenaPlayer(tx, initiator.UserID, "", 0, now); err != nil {
				return err
			}
			r.Kind = fate
			r.ActiveChat = &chat
			if err := tx.Create(&r).Error; storage.IsUniqueConstraintError(err) {
				return arenaHint("本群已有天命对决，请在原面板参与。")
			} else {
				return err
			}
		}
		r.Kind = duel
		if err := tx.Create(&r).Error; err != nil {
			return err
		}
		for _, who := range []model.ArenaEntry{initiator, opponent} {
			p, err := arenaPlayer(tx, who.UserID, who.UserName, cost, now)
			if err != nil {
				return err
			}
			p.RoundID = r.ID
			p.DuelSeat = &p.UserID
			if err = tx.Create(&p).Error; storage.IsUniqueConstraintError(err) {
				return arenaBusy
			} else if err != nil {
				return err
			}
		}
		return nil
	})
	return r, err
}

// Edits happen outside transactions. Only acknowledge the version actually sent.
func saveArena(tx *gorm.DB, r *model.ArenaRound) error {
	r.Revision++
	r.PanelDirty = r.MessageID != 0
	res := tx.Model(r).Where("revision = ?", r.Revision-1).Select("*").Updates(r)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return arenaExpired
	}
	return nil
}

func finishArena(tx *gorm.DB, r *model.ArenaRound, status, reason string) error {
	r.Status, r.Reason, r.ActiveChat = status, reason, nil
	if r.Kind == duel {
		if err := tx.Model(&model.ArenaEntry{}).Where("round_id = ?", r.ID).Update("duel_seat", nil).Error; err != nil {
			return err
		}
	}
	return saveArena(tx, r)
}

func activateArena(id uint, message int, now time.Time) error {
	return storage.RetrySQLiteTransaction(storage.DB, func(tx *gorm.DB) error {
		var r model.ArenaRound
		if err := tx.First(&r, id).Error; err != nil {
			return err
		}
		if r.Status != arenaPublishing {
			return arenaExpired
		}
		r.MessageID = message
		if message <= 0 || !now.Before(r.ExpiresAt) {
			return finishArena(tx, &r, arenaCancelled, "面板未发布，未扣分。")
		}
		r.Status = arenaOpen
		r.ExpiresAt = now.Add(arenaWindow)
		return saveArena(tx, &r)
	})
}

func arenaPoints(tx *gorm.DB, r model.ArenaRound, p model.ArenaEntry, delta int, action string) error {
	name := "天命对决"
	if r.Kind == duel {
		name = "三招定乾坤"
	}
	desc := fmt.Sprintf("%s #%d，%+d 积分", name, r.ID, delta)
	return storage.ApplyPointDeltaInTx(tx, p.UserID, delta, r.Kind+"_"+action, desc, r.Kind, strconv.FormatUint(uint64(r.ID), 10))
}

func joinFate(tx *gorm.DB, r *model.ArenaRound, id int64, name string, now time.Time) error {
	var count int64
	if err := tx.Model(&model.ArenaEntry{}).Where("round_id = ? AND user_id = ?", r.ID, id).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return arenaDuplicate
	}
	p, err := arenaPlayer(tx, id, name, r.Cost, now)
	if err != nil {
		return err
	}
	p.RoundID = r.ID
	p.Score, err = security.RandomIntRange(1, 100)
	if err != nil {
		return err
	}
	if err = tx.Create(&p).Error; err != nil {
		return err
	}
	if err = arenaPoints(tx, *r, p, -r.Cost, "cost"); err != nil {
		return err
	}
	return saveArena(tx, r)
}

// Largest remainders first, with ties resolved by higher placement.
func fatePrizes(n int) (int, []int) {
	if n < 3 {
		return 0, nil
	}
	weights := []int{10}
	if n >= 11 {
		weights = []int{5, 3, 2}
	} else if n >= 6 {
		weights = []int{7, 3}
	}
	total := 5 * n
	pool := total / 10
	available := total - pool
	prizes := make([]int, len(weights))
	rem := make([]int, len(weights))
	left := available
	for i, w := range weights {
		prizes[i], rem[i] = available*w/10, available*w%10
		left -= prizes[i]
	}
	for ; left > 0; left-- {
		best := 0
		for i := range rem {
			if rem[i] > rem[best] {
				best = i
			}
		}
		prizes[best]++
		rem[best] = -1
	}
	return pool, prizes
}

func drawFate(r *model.ArenaRound, players []model.ArenaEntry) error {
	// Shuffle before a stable sort so tied rolls never favor earlier entries.
	for i := len(players) - 1; i > 0; i-- {
		j, err := security.RandomIntRange(0, i)
		if err != nil {
			return err
		}
		players[i], players[j] = players[j], players[i]
	}
	sort.SliceStable(players, func(i, j int) bool { return players[i].Score > players[j].Score })
	pool, prizes := fatePrizes(len(players))
	r.PoolPoints = pool
	for i := range players {
		players[i].Place = i + 1
		if len(players) < 3 {
			players[i].Reward = r.Cost
		} else if i < len(prizes) {
			players[i].Reward = prizes[i]
		}
	}
	return nil
}

// Persist the draw before moving money so a failed payout cannot reroll it.
func advanceArena(id uint, now time.Time) error {
	return storage.RetrySQLiteTransaction(storage.DB, func(tx *gorm.DB) error {
		var r model.ArenaRound
		if err := tx.First(&r, id).Error; err != nil {
			return err
		}
		if now.Before(r.ExpiresAt) {
			return nil
		}
		switch r.Status {
		case arenaPublishing:
			return finishArena(tx, &r, arenaCancelled, "面板发布超时，未扣分。")
		case arenaOpen:
			if r.Kind == duel {
				return finishArena(tx, &r, arenaCancelled, "邀请已超时，双方未扣分。")
			}
		case arenaPlaying:
		default:
			return nil
		}
		players, err := arenaEntries(tx, id)
		if err != nil {
			return err
		}
		r.Status = arenaPaying
		if r.Kind == fate {
			err = drawFate(&r, players)
		} else {
			err = resolveDuel(&r, players, now)
		}
		if err != nil {
			return err
		}
		for i := range players {
			if err = tx.Save(&players[i]).Error; err != nil {
				return err
			}
		}
		return saveArena(tx, &r)
	})
}

func payArena(id uint) (bool, error) {
	var burst bool
	err := storage.RunFusionPoolLockedTransaction(func(tx *gorm.DB) error {
		var r model.ArenaRound
		if err := tx.First(&r, id).Error; err != nil {
			return err
		}
		if r.Status != arenaPaying {
			return nil
		}
		players, err := arenaEntries(tx, id)
		if err != nil {
			return err
		}
		refund := r.Kind == fate && len(players) < 3
		action := "reward"
		if refund {
			action = "refund"
		}
		left := r.Cost*len(players) - r.PoolPoints
		for _, p := range players {
			if p.Reward == 0 {
				continue
			}
			if p.Reward < 0 || p.Reward > left {
				return errors.New("invalid arena reward")
			}
			left -= p.Reward
			if err = storage.EnsureUserWalletFromSnapshotInTx(tx, p.UserID, p.UserName); err != nil {
				return err
			}
			if err = arenaPoints(tx, r, p, p.Reward, action); err != nil {
				return err
			}
		}
		if left != 0 {
			return errors.New("unbalanced arena payout")
		}
		if refund {
			return finishArena(tx, &r, arenaCancelled, "不足 3 人，已全额退还参与积分，未抽成。")
		}
		if _, burst, err = storage.AddPointsToFusionPoolInTx(tx, r.PoolPoints, r.ChatID); err != nil {
			return err
		}
		return finishArena(tx, &r, arenaClosed, r.Reason)
	})
	return burst && err == nil, err
}
