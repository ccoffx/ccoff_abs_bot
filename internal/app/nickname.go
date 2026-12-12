package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	nicknameCommand = "群内昵称"
	nicknamePrefix  = "nickname:"
	nicknameInput   = "WAITING_NICKNAME_INPUT"
	nicknameConfirm = "WAITING_NICKNAME_CONFIRM"
)

func nicknameError(bot *tgbotapi.BotAPI, userID int64, err error) {
	message := "群内昵称暂时无法保存或读取，请稍后重试。"
	switch {
	case errors.Is(err, storage.ErrInvalidNickname), errors.Is(err, storage.ErrNicknameTooLong), errors.Is(err, storage.ErrNicknameUnchanged), errors.Is(err, storage.ErrNicknameStale):
		message = err.Error()
	case errors.Is(err, storage.ErrPointsNotEnough):
		message = "积分不足，昵称未修改，也没有扣除积分。"
	case errors.Is(err, gorm.ErrRecordNotFound):
		message = "尚无档案。请先签到、注册或绑定账号，再设置群内昵称。"
	default:
		log.Printf("群内昵称操作失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}
	telegram.SendPlainText(bot, userID, message)
}

func sendNicknamePanel(bot *tgbotapi.BotAPI, userID int64, text string, rows ...[]tgbotapi.InlineKeyboardButton) bool {
	message := telegram.NewHTMLMessage(userID, text)
	message.DisableWebPagePreview = true
	message.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)
	if _, err := telegram.SendAutoDelete(bot, message); err != nil {
		log.Printf("发送群内昵称面板失败: user=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
		return false
	}
	return true
}

func nicknameButton(label, action string) tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardButtonData(label, nicknamePrefix+action)
}

func openNickname(bot *tgbotapi.BotAPI, telegramUser *tgbotapi.User, action string) {
	userID := telegramUser.ID
	if session := telegram.FindSession(userID); session != nil {
		switch session.GetStep() {
		case "IDLE", nicknameInput, nicknameConfirm:
		default:
			telegram.SendPlainText(bot, userID, "请先完成当前操作，或发送「取消」后再设置群内昵称。")
			return
		}
	}
	telegram.ClearSession(userID)
	var user model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&user).Error; err != nil {
		nicknameError(bot, userID, err)
		return
	}
	storage.RefreshUserDisplayName(&user, telegramUser)
	switch action {
	case "edit":
		telegram.GetSession(userID).SetStep(nicknameInput)
		telegram.SendPlainText(bot, userID, "请发送 1–16 个可见字符作为群内昵称。可以使用中文、其他语言、标点和 emoji。发送「取消」可退出。")
	case "reset":
		previewNickname(bot, user, "")
	default:
		price := "首次设置免费"
		if user.NicknameChanged {
			price = fmt.Sprintf("下次修改：%d 积分", storage.NicknameChangePrice)
		}
		rows := [][]tgbotapi.InlineKeyboardButton{tgbotapi.NewInlineKeyboardRow(nicknameButton("设置昵称", "edit"))}
		if user.Nickname != "" {
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(nicknameButton("恢复默认（免费）", "reset")))
		}
		sendNicknamePanel(bot, userID, fmt.Sprintf("群内昵称：%s\n%s\n\n仅用于 Bot 的群聊玩法展示，不影响 ABS 登录或 Telegram 名字。", textfmt.TelegramNameHTML(userID, user.GroupDisplayLabel()), price), rows...)
	}
}

func previewNickname(bot *tgbotapi.BotAPI, user model.User, name string) {
	price, err := storage.NicknameQuote(user, name)
	if err != nil {
		nicknameError(bot, user.TelegramID, err)
		return
	}
	nonce := security.GenerateRandomCode(12)
	session := telegram.GetSession(user.TelegramID)
	session.SetTemp("nickname_nonce", nonce)
	session.SetTemp("nickname_name", name)
	session.SetTemp("nickname_profile", strconv.FormatUint(uint64(user.ID), 10))
	session.SetTemp("nickname_version", strconv.FormatUint(uint64(user.NicknameVersion), 10))
	session.SetTemp("nickname_price", strconv.Itoa(price))
	session.SetStep(nicknameConfirm)
	display := textfmt.TelegramNameHTML(user.TelegramID, name)
	if name == "" {
		resetUser := user
		resetUser.Nickname = ""
		display = textfmt.TelegramNameHTML(user.TelegramID, resetUser.GroupDisplayLabel()) + "（默认）"
	}
	controls := tgbotapi.NewInlineKeyboardRow(nicknameButton("确认", "ok:"+nonce), nicknameButton("取消", "cancel:"+nonce))
	if !sendNicknamePanel(bot, user.TelegramID, fmt.Sprintf("当前昵称：%s\n修改后：%s\n本次费用：%d 积分（余额：%d）", textfmt.TelegramNameHTML(user.TelegramID, user.GroupDisplayLabel()), display, price, user.Points), controls) {
		telegram.ClearSession(user.TelegramID)
	}
}

func handleNicknameMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) bool {
	if !msg.Chat.IsPrivate() || msg.Chat.ID != msg.From.ID {
		return false
	}
	step := session.GetStep()
	if step == nicknameInput && msg.Text != "" {
		name, err := storage.NormalizeNickname(msg.Text)
		if err != nil {
			nicknameError(bot, msg.From.ID, err)
			return true
		}
		var user model.User
		if err := storage.DB.Where("telegram_id = ?", msg.From.ID).First(&user).Error; err != nil {
			nicknameError(bot, msg.From.ID, err)
			return true
		}
		previewNickname(bot, user, name)
		return true
	}
	if step == "IDLE" && strings.TrimSpace(msg.Text) == nicknameCommand {
		openNickname(bot, msg.From, "home")
		return true
	}
	return false
}

func handleNicknameCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if !strings.HasPrefix(cb.Data, nicknamePrefix) {
		return false
	}
	if cb.Message == nil || cb.Message.Chat == nil || !cb.Message.Chat.IsPrivate() || cb.Message.Chat.ID != cb.From.ID {
		telegram.AnswerCallback(bot, cb.ID, "请在自己的私聊中设置昵称。")
		return true
	}
	userID := cb.From.ID
	action, nonce, _ := strings.Cut(strings.TrimPrefix(cb.Data, nicknamePrefix), ":")
	switch action {
	case "home", "edit", "reset":
		telegram.AnswerCallback(bot, cb.ID, "")
		openNickname(bot, cb.From, action)
	case "ok", "cancel":
		session := telegram.FindSession(userID)
		if nonce == "" || session == nil || session.GetStep() != nicknameConfirm || nonce != session.GetTemp("nickname_nonce") {
			telegram.AnswerCallback(bot, cb.ID, "这条预览已失效，请重新打开群内昵称。")
			return true
		}
		telegram.ClearSession(userID)
		telegram.AnswerCallback(bot, cb.ID, "")
		if action == "cancel" {
			telegram.SendPlainText(bot, userID, "已取消，昵称和积分未变。")
			return true
		}
		profile, profileErr := strconv.ParseUint(session.GetTemp("nickname_profile"), 10, strconv.IntSize)
		version, versionErr := strconv.ParseUint(session.GetTemp("nickname_version"), 10, strconv.IntSize)
		price, priceErr := strconv.Atoi(session.GetTemp("nickname_price"))
		if profileErr != nil || versionErr != nil || priceErr != nil {
			nicknameError(bot, userID, storage.ErrNicknameStale)
			return true
		}
		if err := storage.ApplyNickname(storage.DB, userID, uint(profile), uint(version), session.GetTemp("nickname_name"), price); err != nil {
			nicknameError(bot, userID, err)
			return true
		}
		telegram.SendPlainText(bot, userID, fmt.Sprintf("群内昵称已更新。本次花费 %d 积分。", price))
	default:
		telegram.AnswerCallback(bot, cb.ID, "未知昵称操作。")
	}
	return true
}
