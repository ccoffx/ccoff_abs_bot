package market

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/spiritfire"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

const fireListingAction = "market_list"
const fireListingStep = "SPIRIT_FIRE_LISTING"
const firePricePrompt = "请回复这条消息，输入异火挂牌的整数单价。"

type fireListingDraft struct {
	FireID     uint
	AcquiredAt time.Time
	MessageID  int
	PromptID   int
	ExpiresAt  time.Time
	QuoteID    string
}

func fireListingQuote(db *gorm.DB, user int64, draft fireListingDraft, price int, now time.Time) (model.SpiritFireQuote, string, error) {
	var quote model.SpiritFireQuote
	var name string
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		fire, pricing, err := spiritFireListingTerms(tx, user, draft.FireID, now)
		if err != nil {
			return err
		}
		if !fire.AcquiredAt.Equal(draft.AcquiredAt) || !now.Before(draft.ExpiresAt) {
			return spiritfire.ErrChanged
		}
		if err := pricing.validate(price); err != nil {
			return err
		}
		name = fire.Name
		quote = model.SpiritFireQuote{ID: security.GenerateRandomCode(24), UserID: user, FireID: fire.ID, Action: fireListingAction, Points: price, AcquiredAt: fire.AcquiredAt, ExpiresAt: draft.ExpiresAt, RulesJSON: spiritfire.Encode(pricing)}
		return tx.Create(&quote).Error
	})
	return quote, name, err
}

func confirmFireListing(db *gorm.DB, user int64, name, key string, now time.Time) (model.MarketplaceListing, bool, error) {
	var listing model.MarketplaceListing
	created := false
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := spiritfire.Lock(tx); err != nil {
			return err
		}
		var quote model.SpiritFireQuote
		if err := tx.Where("id = ? AND user_id = ? AND action = ?", key, user, fireListingAction).First(&quote).Error; err != nil {
			return err
		}
		if quote.Done {
			return json.Unmarshal([]byte(quote.ResultJSON), &listing)
		}
		if !now.Before(quote.ExpiresAt) {
			return errors.New("挂牌确认已过期，请重新定价。")
		}
		fire, pricing, err := spiritFireListingTerms(tx, user, quote.FireID, now)
		if err != nil {
			return err
		}
		if !fire.AcquiredAt.Equal(quote.AcquiredAt) || quote.RulesJSON != spiritfire.Encode(pricing) {
			return spiritfire.ErrChanged
		}
		if err := pricing.validate(quote.Points); err != nil {
			return err
		}
		listing, err = insertSpiritFireListing(tx, user, name, fire, quote.Points, now)
		if err != nil {
			return err
		}
		if err := tx.Model(&quote).Updates(map[string]any{"done": true, "result_json": spiritfire.Encode(listing)}).Error; err != nil {
			return err
		}
		created = true
		return nil
	})
	return listing, created && err == nil, err
}

func getFireListingDraft(user int64) (*telegram.SessionState, fireListingDraft, bool) {
	session := telegram.GetSession(user)
	var draft fireListingDraft
	ok := session.GetStep() == fireListingStep && json.Unmarshal([]byte(session.GetTemp("fire_listing")), &draft) == nil
	return session, draft, ok
}

func saveFireListingDraft(session *telegram.SessionState, draft fireListingDraft) {
	session.SetTemp("fire_listing", spiritfire.Encode(draft))
	session.SetStep(fireListingStep)
}

func LeaveSpiritFireListing(user int64) {
	if value, ok := telegram.UserSessions.Load(user); ok {
		session := value.(*telegram.SessionState)
		if session.GetStep() == fireListingStep {
			session.SetStep("IDLE")
		}
	}
}

func fireListingButtons(buttons ...tgbotapi.InlineKeyboardButton) tgbotapi.InlineKeyboardMarkup {
	return telegram.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(buttons...))
}

func fireListingButton(text, data string) tgbotapi.InlineKeyboardButton {
	return tgbotapi.NewInlineKeyboardButtonData(text, "fl:"+data)
}

func startFireListing(bot *tgbotapi.BotAPI, user int64, message int, id uint, now time.Time) {
	LeaveSpiritFireListing(user)
	fire, pricing, err := spiritFireListingTerms(storage.DB, user, id, now)
	if err != nil {
		game.ShowOwnedSpiritFireCard(bot, user, message, id, "⚠️ "+textfmt.FormatPlainError(err), now)
		return
	}
	if pricing.Min > pricing.Max {
		game.ShowOwnedSpiritFireCard(bot, user, message, id, "⚠️ "+errMarketplaceNoAllowedPrice.Error(), now)
		return
	}
	text := fmt.Sprintf("🏷 <b>上架 · %s</b>\n\n%s\n\n挂牌 48 小时，成交手续费沿用交易行规则。上架锁定异火，并从明日搭配移除，不影响今日已生效的搭配。\n\n请回复下方提示输入单价；确认前不会挂牌。", html.EscapeString(fire.Name), html.EscapeString(pricing.text()))
	cardID, err := telegram.ShowHTMLCard(bot, user, message, text, fireListingButtons(fireListingButton("取消", fmt.Sprintf("back:%d", id))))
	if err != nil {
		log.Printf("打开异火定价卡片失败: user=%d err=%s", user, textfmt.FormatTelegramSendError(err))
		telegram.SendPlainText(bot, user, "定价卡暂时无法打开，异火未上架。请重新点击「上架」。")
		return
	}
	prompt := tgbotapi.NewMessage(user, firePricePrompt)
	prompt.ReplyMarkup = tgbotapi.ForceReply{ForceReply: true}
	sent, err := bot.Send(prompt)
	if err != nil {
		game.ShowOwnedSpiritFireCard(bot, user, cardID, id, "⚠️ 定价提示发送失败，请重试。", now)
		return
	}
	saveFireListingDraft(telegram.GetSession(user), fireListingDraft{FireID: id, AcquiredAt: fire.AcquiredAt, MessageID: cardID, PromptID: sent.MessageID, ExpiresAt: now.Add(15 * time.Minute)})
}

func HandleSpiritFirePriceReply(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil || !msg.Chat.IsPrivate() || msg.Chat.ID != msg.From.ID || msg.ReplyToMessage == nil {
		return false
	}
	if textfmt.IsReservedBotInput(text) {
		return false
	}
	reply := msg.ReplyToMessage
	if reply.From == nil || reply.From.ID != bot.Self.ID || reply.Text != firePricePrompt {
		return false
	}
	user, now := msg.From.ID, time.Now()
	session, draft, ok := getFireListingDraft(user)
	if !ok || draft.PromptID != reply.MessageID || !now.Before(draft.ExpiresAt) || draft.QuoteID != "" {
		telegram.SendPlainText(bot, user, "此定价提示已失效，请回到异火详情重新上架。")
		return true
	}
	price, err := strconv.Atoi(text)
	if err != nil || price <= 0 {
		telegram.SendPlainText(bot, user, "请输入正整数积分单价，并回复原定价提示。")
		return true
	}
	quote, name, err := fireListingQuote(storage.DB, user, draft, price, now)
	if err != nil {
		var priceErr *marketplacePriceError
		if errors.As(err, &priceErr) {
			telegram.SendPlainText(bot, user, marketplaceCreateErrorText(err)+"\n请回复原定价提示重试。")
		} else {
			session.SetStep("IDLE")
			game.ShowOwnedSpiritFireCard(bot, user, draft.MessageID, draft.FireID, "⚠️ "+textfmt.FormatPlainError(err), now)
		}
		return true
	}
	keys := fireListingButtons(fireListingButton("确认上架", "confirm:"+quote.ID), fireListingButton("取消", "cancel:"+quote.ID))
	cardID, err := telegram.ShowHTMLCard(bot, user, draft.MessageID, fmt.Sprintf("🏷 <b>确认上架 · %s</b>\n\n单价：%d 积分\n挂牌 48 小时。上架后异火锁定，并从明日搭配移除。", html.EscapeString(name), price), keys)
	if err != nil {
		log.Printf("发送异火挂牌确认失败: user=%d err=%s", user, textfmt.FormatTelegramSendError(err))
		if cancelErr := spiritfire.CancelQuote(storage.DB, user, quote.ID, fireListingAction); cancelErr != nil {
			log.Printf("撤销未送达的异火挂牌确认失败: user=%d err=%s", user, textfmt.FormatPlainError(cancelErr))
		}
		telegram.SendPlainText(bot, user, "挂牌确认卡发送失败，异火未上架。请回复原定价提示重试。")
		return true
	}
	draft.MessageID = cardID
	draft.QuoteID = quote.ID
	saveFireListingDraft(session, draft)
	return true
}

func HandleSpiritFireListingCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery) bool {
	if !strings.HasPrefix(cb.Data, "fl:") {
		return false
	}
	if cb.From == nil || cb.Message == nil || cb.Message.Chat == nil || !cb.Message.Chat.IsPrivate() || cb.Message.Chat.ID != cb.From.ID {
		telegram.AnswerCallback(bot, cb.ID, "请在本人私聊中操作。")
		return true
	}
	telegram.AnswerCallback(bot, cb.ID, "")
	user, message, now := cb.From.ID, cb.Message.MessageID, time.Now()
	action, value, _ := strings.Cut(strings.TrimPrefix(cb.Data, "fl:"), ":")
	show := func(id uint, notice string) { game.ShowOwnedSpiritFireCard(bot, user, message, id, notice, now) }
	session, draft, active := getFireListingDraft(user)
	switch action {
	case "start", "back":
		id, err := strconv.ParseUint(value, 10, 32)
		if err != nil || id == 0 {
			break
		}
		if action == "start" {
			startFireListing(bot, user, message, uint(id), now)
		} else {
			if active && draft.MessageID == message && draft.FireID == uint(id) {
				if draft.QuoteID != "" {
					if err := spiritfire.CancelQuote(storage.DB, user, draft.QuoteID, fireListingAction); err != nil {
						show(uint(id), "⚠️ "+textfmt.FormatPlainError(err))
						break
					}
				}
				session.SetStep("IDLE")
			}
			show(uint(id), "已返回异火详情。")
		}
	case "confirm", "cancel":
		var quote model.SpiritFireQuote
		if err := storage.DB.Where("id = ? AND user_id = ? AND action = ?", value, user, fireListingAction).First(&quote).Error; err != nil {
			telegram.SendPlainText(bot, user, "挂牌确认已失效，请回到异火详情重试。")
			break
		}
		if !quote.Done && (!active || draft.QuoteID != value || draft.MessageID != message || !now.Before(quote.ExpiresAt)) {
			show(quote.FireID, "⚠️ 挂牌确认已失效，请重新定价。")
			break
		}
		if action == "cancel" && !quote.Done {
			if err := spiritfire.CancelQuote(storage.DB, user, quote.ID, fireListingAction); err != nil {
				show(quote.FireID, "⚠️ "+textfmt.FormatPlainError(err))
				break
			}
			session.SetStep("IDLE")
			show(quote.FireID, "已取消挂牌。")
			break
		}
		listing, created, err := confirmFireListing(storage.DB, user, textfmt.GetTelegramDisplayName(cb.From), quote.ID, now)
		if active && draft.QuoteID == value {
			session.SetStep("IDLE")
		}
		if err != nil {
			show(quote.FireID, "⚠️ 上架失败："+textfmt.FormatPlainError(err))
			break
		}
		if created {
			notifyMarketplaceListingCreated(bot, listing.ID, spiritfire.ListingType, listing.Name, listing.Price, 1, listing.SellerName)
		}
		show(quote.FireID, fmt.Sprintf("✅ 挂牌回执：商品 #%d，单价 %d 积分，原挂牌时长 48 小时。", listing.ID, listing.Price))
	case "delist":
		fireText, listingText, _ := strings.Cut(value, ":")
		fireID, fireErr := strconv.ParseUint(fireText, 10, 32)
		listingID, listingErr := strconv.ParseUint(listingText, 10, 32)
		if fireErr != nil || listingErr != nil || fireID == 0 || listingID == 0 {
			break
		}
		LeaveSpiritFireListing(user)
		var fire model.SpiritFire
		if err := storage.DB.Where("id = ? AND owner_id = ? AND listing_id = ?", fireID, user, listingID).First(&fire).Error; err != nil {
			show(uint(fireID), "此挂牌已变化，请查看最新状态。")
			break
		}
		_, _, err := closeMarketplaceListingScopedWithAudit(storage.DB, user, uint(listingID), true, 0, "")
		if err != nil {
			if errors.Is(err, storage.ErrMarketplaceSellerMismatch) {
				handleMarketplaceSellerMismatch(bot, uint(listingID), "manual_close")
			}
			show(fire.ID, "⚠️ 下架失败："+textfmt.FormatPlainError(err))
		} else {
			show(fire.ID, "✅ 已下架并解除锁定，可重新选择启用。")
		}
	}
	return true
}
