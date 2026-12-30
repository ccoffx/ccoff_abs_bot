package activity

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const FateTip = "🎲 群内发送「天命对决」，点击参与扣 5 积分。斗师及以上正式账号可参加，60 秒后开奖，不足 3 人全退。总投入的 10% 向下取整入天道奖池。3～5 人第一名独得余款，6～10 人前两名按 7:3 分，11 人以上前三名按 5:3:2 分。"
const DuelTip = "⚔️ 群内回复对手发送「斗法」或「斗法 10」。双方须为斗师及以上正式账号，各投入 5、10、15 或 20 分，默认 5 分。应战后各用 100 点斗气秘密分配三招，逐招比大小，胜招多者获得总投入的 90%，其余入天道奖池。"

func arenaError(err error) string {
	var h arenaHint
	switch {
	case errors.As(err, &h):
		return h.Error()
	case errors.Is(err, storage.ErrPointsNotEnough):
		return arenaPoor.Error()
	case errors.Is(err, gorm.ErrRecordNotFound):
		return arenaInvalid.Error()
	}
	log.Printf("群对决操作失败: %s", textfmt.FormatPlainError(err))
	return "操作暂未完成，请稍后重试。可在我的流水核对积分。"
}

func arenaIdentity(u *tgbotapi.User) model.ArenaEntry {
	return model.ArenaEntry{UserID: u.ID, UserName: textfmt.GetTelegramDisplayName(u)}
}

func publishArena(bot *tgbotapi.BotAPI, chat int64, cost int, host, opponent model.ArenaEntry) error {
	r, err := createArena(chat, cost, host, opponent, time.Now())
	if err != nil {
		return err
	}
	// A placeholder is inert even if Telegram times out after accepting it.
	panel, err := loadArenaPanel(r.ID)
	if err != nil {
		if cancelErr := activateArena(r.ID, 0, time.Now()); cancelErr != nil {
			log.Printf("取消对局失败: %v", cancelErr)
		}
		return err
	}
	body, _ := panel.render()
	sent, sendErr := telegram.SendAutoDeleteLiteral(bot, telegram.NewHTMLMessage(chat, body))
	if sendErr != nil {
		if err = activateArena(r.ID, 0, time.Now()); err != nil {
			log.Printf("取消发布失败的对局: %v", err)
		}
		return sendErr
	}
	return activateArena(r.ID, sent.MessageID, time.Now())
}

func HandleArenaCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "天命对决":
		if len(fields) != 1 {
			return false
		}
	case "斗法", "三招定乾坤":
	default:
		return false
	}
	if msg == nil || msg.Chat == nil || msg.From == nil || msg.From.IsBot {
		return true
	}
	chat := msg.Chat.ID
	isFate := fields[0] == "天命对决"
	if chat >= 0 {
		tip := DuelTip
		if isFate {
			tip = FateTip
		}
		telegram.SendPlainText(bot, chat, tip)
		return true
	}
	telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
	var opponent model.ArenaEntry
	cost := 5
	if !isFate {
		target := msg.ReplyToMessage
		if target == nil || target.From == nil || target.From.IsBot || target.SenderChat != nil || target.From.ID <= 0 || target.From.ID == msg.From.ID {
			telegram.SendPlainText(bot, chat, "请回复另一位群友的消息发送「斗法」或「斗法 10」，不能挑战自己或机器人。")
			return true
		}
		opponent = arenaIdentity(target.From)
		if len(fields) > 1 {
			var err error
			cost, err = strconv.Atoi(fields[1])
			if err != nil || len(fields) != 2 || strconv.Itoa(cost) != fields[1] {
				telegram.SendPlainText(bot, chat, arenaStake.Error())
				return true
			}
		}
	}
	if err := publishArena(bot, chat, cost, arenaIdentity(msg.From), opponent); err != nil {
		telegram.SendPlainText(bot, chat, arenaError(err))
	}
	return true
}

func fateResult(tx *gorm.DB, r *model.ArenaRound, uid int64, action string) (string, error) {
	if action == "result" {
		var p model.ArenaEntry
		err := tx.Where("round_id = ? AND user_id = ?", r.ID, uid).First(&p).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "你未参与本局。", nil
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("天命值 %d，第 %d 名。投入 %d 分，到账 %d 分，净%+d 分。", p.Score, p.Place, r.Cost, p.Reward, p.Reward-r.Cost), nil
	}
	page, err := strconv.Atoi(strings.TrimPrefix(action, "page"))
	if !strings.HasPrefix(action, "page") || err != nil || page < 0 {
		return "", arenaInvalid
	}
	var n int64
	if err = tx.Model(&model.ArenaEntry{}).Where("round_id = ?", r.ID).Count(&n).Error; err != nil {
		return "", err
	}
	if page >= (int(n)+arenaPageSize-1)/arenaPageSize {
		return "", arenaInvalid
	}
	r.Page = page
	return "已切换排名页。", saveArena(tx, r)
}

func arenaAction(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, now time.Time) (string, error) {
	if cb.From == nil || cb.From.ID <= 0 || cb.From.IsBot || cb.Message == nil || cb.Message.Chat == nil || cb.Message.Chat.ID >= 0 || cb.Message.MessageID <= 0 {
		return "", arenaInvalid
	}
	parts := strings.Split(cb.Data, ":")
	if len(parts) != 4 || parts[0] != "arena" {
		return "", arenaInvalid
	}
	id, err := strconv.ParseUint(parts[1], 10, 63)
	if err != nil || id == 0 {
		return "", arenaInvalid
	}
	stage, err := strconv.Atoi(parts[2])
	if err != nil {
		return "", arenaInvalid
	}
	chat, uid, action := cb.Message.Chat.ID, cb.From.ID, parts[3]
	var answer string
	var rematch []model.ArenaEntry
	var cost int
	err = storage.RetrySQLiteTransaction(storage.DB, func(tx *gorm.DB) error {
		rematch = nil
		var r model.ArenaRound
		if err := tx.First(&r, id).Error; err != nil {
			return err
		}
		if r.ChatID != chat || r.MessageID != cb.Message.MessageID || stage != r.Stage {
			return arenaInvalid
		}
		if r.Status == arenaClosed {
			if r.Kind == fate {
				var e error
				answer, e = fateResult(tx, &r, uid, action)
				return e
			}
			if action != "again" {
				return arenaExpired
			}
			players, e := arenaEntries(tx, r.ID)
			if e != nil {
				return e
			}
			if len(players) != 2 || (players[0].UserID != uid && players[1].UserID != uid) {
				return arenaInvalid
			}
			if players[1].UserID == uid {
				players[0], players[1] = players[1], players[0]
			}
			rematch, cost = players, r.Cost
			return nil
		}
		if (r.Status != arenaOpen && r.Status != arenaPlaying) || !now.Before(r.ExpiresAt) {
			return arenaExpired
		}
		if r.Kind == fate {
			if action != "join" || r.Status != arenaOpen {
				return arenaInvalid
			}
			answer = "参与成功，已扣 5 积分。"
			return joinFate(tx, &r, uid, textfmt.GetTelegramDisplayName(cb.From), now)
		}
		var e error
		answer, e = duelAction(tx, &r, uid, action, now)
		return e
	})
	if err == nil && rematch != nil {
		err = publishArena(bot, chat, cost, rematch[0], rematch[1])
		answer = "已发起新邀请，等待对方应战。"
	}
	return answer, err
}

func HandleArenaCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if cb == nil || !strings.HasPrefix(cb.Data, "arena:") {
		return false
	}
	answer, err := arenaAction(bot, cb, time.Now())
	if err != nil {
		answer = arenaError(err)
	}
	if strings.HasSuffix(cb.Data, ":view") || strings.HasSuffix(cb.Data, ":result") {
		telegram.AnswerCallbackAlert(bot, cb.ID, answer)
	} else {
		telegram.AnswerCallback(bot, cb.ID, answer)
	}
	return true
}

func settleArenas(bot *tgbotapi.BotAPI, now time.Time) error {
	var due []model.ArenaRound
	if err := storage.DB.Where("status = ? OR (status IN ? AND expires_at <= ?)", arenaPaying, []string{arenaPublishing, arenaOpen, arenaPlaying}, now).Order("id").Find(&due).Error; err != nil {
		return err
	}
	var burstChat int64
	for _, r := range due {
		if r.Status != arenaPaying {
			if err := advanceArena(r.ID, now); err != nil {
				log.Printf("对局 #%d 开奖失败，将重试: %v", r.ID, err)
				continue
			}
		}
		burst, err := payArena(r.ID)
		if err != nil {
			log.Printf("对局 #%d 结算失败，将重试: %v", r.ID, err)
		}
		if burst {
			burstChat = r.ChatID
		}
	}
	if burstChat != 0 {
		telegram.NotifyFusionPoolBurst(bot, burstChat, "对决积分注入天道")
	}
	return nil
}

func editArena(bot *tgbotapi.BotAPI, id uint) error {
	a, err := loadArenaPanel(id)
	if err != nil || !a.PanelDirty || a.MessageID <= 0 {
		return err
	}
	body, k := a.render()
	edit := tgbotapi.NewEditMessageText(a.ChatID, a.MessageID, body)
	edit.ParseMode = tgbotapi.ModeHTML
	edit.ReplyMarkup = &k
	_, err = bot.Request(edit)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "message is not modified") && !telegram.IsTelegramMessageUnavailableForEdit(err) {
		return err
	}
	return storage.DB.Model(&model.ArenaRound{}).Where("id = ? AND revision = ?", id, a.Revision).Update("panel_dirty", false).Error
}

func refreshArenas(bot *tgbotapi.BotAPI) error {
	var ids []uint
	if err := storage.DB.Model(&model.ArenaRound{}).Where("panel_dirty = ?", true).Order("id").Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		if err := editArena(bot, id); err != nil {
			log.Printf("对局 #%d 面板刷新失败: %s", id, textfmt.FormatTelegramSendError(err))
		}
	}
	return nil
}

func StartArenaScheduler(bot *tgbotapi.BotAPI) {
	// Never let a slow group panel block another group's payout.
	for _, task := range []func() error{func() error { return settleArenas(bot, time.Now()) }, func() error { return refreshArenas(bot) }} {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				func() {
					defer func() {
						if v := recover(); v != nil {
							log.Printf("群对决巡检异常: %v", v)
						}
					}()
					if err := task(); err != nil {
						log.Printf("群对决巡检失败: %v", err)
					}
				}()
				<-ticker.C
			}
		}()
	}
}
