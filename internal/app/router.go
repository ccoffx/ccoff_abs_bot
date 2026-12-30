package app

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"

	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/joinverify"
	"ccoff-abs-bot/internal/market"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	"ccoff-abs-bot/internal/titles"
)

// Channel posts, automatic discussion forwards and anonymous senders do not
// identify a person whose membership or business session can be checked.
func isInteractiveUserMessage(msg *tgbotapi.Message) bool {
	return msg != nil && msg.Chat != nil && msg.From != nil &&
		!msg.From.IsBot && msg.SenderChat == nil && !msg.IsAutomaticForward && msg.Chat.Type != "channel"
}

func rejectStaleBookRequestReply(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) bool {
	previewID := session.GetTemp("book_confirm_message_id")
	if msg.ReplyToMessage == nil || previewID == "" || strconv.Itoa(msg.ReplyToMessage.MessageID) == previewID {
		return false
	}
	telegram.SendPlainText(bot, msg.Chat.ID, "请核对最新的求书确认消息，再直接回复该消息。")
	return true
}

// Nested command gates share the same successful group and channel check.
func hasNoticeGroupAccess(bot *tgbotapi.BotAPI, userID int64) bool {
	if joinVerification != nil {
		ok, _ := joinVerification.Check(userID)
		return ok
	}
	return telegram.IsUserInGroupFresh(bot, userID, config.AppConfig.NoticeGroupID)
}

func handleInteractiveMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	processInteractiveMessage(bot, msg, false)
}

// A synthetic menu message belongs to the callback that already checked the
// group. Channel verification still observes invalidations during dispatch.
func processInteractiveMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, groupChecked bool) {
	if !isInteractiveUserMessage(msg) {
		return
	}

	userID := msg.From.ID
	chatID := msg.Chat.ID
	text := strings.TrimSpace(msg.Text)
	if joinVerification != nil && (len(msg.NewChatMembers) > 0 || msg.LeftChatMember != nil) {
		return
	}
	if !msg.Chat.IsPrivate() && market.HandleMisplacedMarketplaceCard(bot, msg, telegram.FindSession(userID)) {
		return
	}
	if msg.Chat.IsPrivate() && joinverify.IsStart(text) {
		if joinVerification == nil {
			telegram.SendPlainText(bot, chatID, "入群验证当前未启用。")
		} else if hint := joinVerification.Start(msg); hint != "" {
			telegram.SendPlainText(bot, chatID, hint)
		}
		return
	}
	if joinVerification != nil {
		_, referral := account.ParseReferralStartPayload(text)
		plainStart := msg.Chat.IsPrivate() && telegram.IsTelegramCommandText(text, "/start") && !referral && !activity.IsLotteryStart(text)
		if !plainStart {
			if ok, hint := joinVerification.Check(userID); !ok {
				sendJoinVerificationAccessMessage(bot, chatID, userID, hint)
				return
			}
		}
	}

	routeMessage(bot, msg, text, groupChecked)
}

func routeMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, groupChecked bool) {
	userID, chatID := msg.From.ID, msg.Chat.ID
	var pastedCashoutSession *telegram.SessionState
	var pricePromptReply bool
	if msg.Chat.IsPrivate() {
		if telegram.IsTelegramCommandText(text, "/start") {
			telegram.ClearSession(userID)
			if activity.IsLotteryStart(text) {
				if config.AppConfig.NoticeGroupID != 0 && !hasNoticeGroupAccess(bot, userID) {
					telegram.SendPlainText(bot, chatID, "请先加入官方交流群再参与活动。")
					return
				}
				activity.HandleLotteryStart(bot, msg, text)
				return
			}
			if code, ok := account.ParseReferralStartPayload(text); ok {
				if err := account.ValidateReferralCodeForStart(code, userID); err != nil {
					if errors.Is(err, storage.ErrReferralSelfInvite) {
						telegram.ReplyText(bot, chatID, "❌ 不能使用自己的邀请链接注册新人体验。")
					} else if errors.Is(err, storage.ErrReferralInvalidCode) || errors.Is(err, storage.ErrReferralInviterNotEligible) {
						telegram.ReplyText(bot, chatID, "❌ 邀请链接无效或已停用。")
					} else {
						log.Printf("⚠️ 邀请链接预校验失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
						telegram.ReplyText(bot, chatID, "❌ 邀请链接暂时读取失败，请稍后再试。")
					}
					return
				}
				var u model.User
				if err := storage.DB.Where("telegram_id = ? AND abs_user_id <> ?", userID, "").First(&u).Error; err == nil {
					telegram.ReplyText(bot, chatID, "⚠️ 您已经拥有听书账号，不能重复领取新人体验。")
					return
				} else if !errors.Is(err, gorm.ErrRecordNotFound) {
					log.Printf("⚠️ 邀请链接注册读取本地正式账号失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
					telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后再试。")
					return
				}
				session := telegram.GetSession(userID)
				session.SetTemp("referral_code", code)
				session.SetStep("WAITING_REG_USER")
				telegram.ReplyText(bot, chatID, fmt.Sprintf("🎧 欢迎领取新人体验。\n\n通过邀请链接注册可获得 `%d` 天体验权限；体验期内累计听书满 `%.0f` 小时，系统将**自动**为您延长 `%d` 天体验，无需手动领取。\n\n第一步：请输入您想要的用户名\n仅限 3-20 位字母、数字或下划线。", storage.ReferralTrialDays, storage.ReferralTaskHours, storage.ReferralTrialDays))
				telegram.UserSessions.Store(userID, session)
				return
			}
			telegram.SendUserMainMenu(bot, chatID, "👋 欢迎使用【昔风听书助手】：")
			return
		}

		if telegram.IsTelegramCommandText(text, "/admin") {
			telegram.ClearSession(userID)
			role := storage.GetUserRole(userID)
			if role == "super_admin" {
				telegram.SendMenu(bot, chatID, "👑 欢迎进入超级管理员控制台：", telegram.SuperAdminMenu)
			} else if role == "admin" {
				telegram.SendMenu(bot, chatID, "🛠️ 欢迎进入普通管理员控制台：", telegram.NormalAdminMenu)
			} else {
				telegram.ReplyText(bot, chatID, "❌ 拒绝访问：您没有管理员权限。")
			}
			return
		}

		session := telegram.FindSession(userID)
		reply := msg.ReplyToMessage
		pricePromptReply = isCurrentBookRequestPriceReply(bot, reply, session)
		if isBookRequestPriceReply(bot, reply) && !pricePromptReply && text != bookRequestPriceCommand {
			telegram.SendPlainText(bot, chatID, bookRequestPriceStale)
			return
		}
		if reply != nil && reply.From != nil && reply.From.ID == bot.Self.ID && books.IsBookRequestConfirmationMessage(reply.Text) &&
			(session == nil || session.GetStep() != "WAITING_BOOK_CONFIRM" || strconv.Itoa(reply.MessageID) != session.GetTemp("book_confirm_message_id")) {
			telegram.SendPlainText(bot, chatID, "这条求书确认消息已失效，请使用最新的求书提示。")
			return
		}
		if game.HandleStaleBreakthroughReply(bot, msg, session, text) {
			return
		}
		if text != bookRequestPriceCommand {
			if handleGroupReplyAdminMessage(bot, msg, text) || handleGroupAdminMessage(bot, msg, text) {
				return
			}
		}

		if strings.ContainsRune(text, '\n') {
			session := telegram.GetSession(userID)
			if session.GetStep() == codeCashoutInputStep {
				pastedCashoutSession = session
			}
		}
		if text == "取消" || (pastedCashoutSession == nil && !pricePromptReply && strings.Contains(text, "返回") && (session == nil || session.GetStep() != nicknameInput || text == "返回主菜单")) {
			step := ""
			if session != nil {
				step = session.GetStep()
			}
			if text == "取消" {
				switch step {
				case nicknameInput, nicknameConfirm:
					telegram.ClearSession(userID)
					telegram.SendUserMainMenu(bot, chatID, "已取消，昵称和积分未变。")
					return
				case "WAITING_BOOK_CONFIRM":
					if rejectStaleBookRequestReply(bot, msg, session) {
						return
					}
				case "WAITING_CONFIRM_BREAKTHROUGH":
					game.HandleBreakthroughConfirmation(bot, msg, session, text)
					return
				}
			}
			telegram.ClearSession(userID)
			notice := "✅ 已为您切换至主菜单："
			if text == "取消" && chatID == userID && storage.DB != nil && step != bookRequestPriceInputStep && step != "WAITING_BOOK_CONFIRM" && step != "WAITING_BOOK_LINK" {
				cancelled, err := game.CancelPendingSpiritFireCards(userID, time.Now())
				if err != nil {
					log.Printf("取消异火确认单失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
					notice = "已返回主菜单，但未能撤销异火确认单。请稍后重试，暂勿点击旧卡片上的确认。"
				} else if cancelled > 0 {
					notice = "✅ 已取消待确认的异火操作，并返回主菜单："
				}
			}
			telegram.SendUserMainMenu(bot, chatID, notice)
			return
		}
	}

	if !groupChecked && joinVerification == nil && config.AppConfig.NoticeGroupID != 0 && !telegram.IsMessageFromNoticeGroup(msg) && !hasNoticeGroupAccess(bot, userID) {
		if msg.Chat.IsPrivate() {
			telegram.ReplyText(bot, chatID, "⚠️ **访问受限：您尚未加入官方交流群！**\n\n为了保障社群的健康生态，本机器人系统仅对官方群成员开放。\n👉 您必须先加入我们的官方大群，才能解锁各项功能。")
		}
		return
	}

	if pastedCashoutSession != nil {
		quoteCodeCashout(bot, msg, pastedCashoutSession, text)
		return
	}
	session := telegram.GetSession(userID)
	if handleNicknameMessage(bot, msg, session) {
		return
	}
	if msg.Chat.IsPrivate() && text != bookRequestPriceCommand && text != nicknameCommand && !pricePromptReply {
		if textfmt.IsReservedBotInput(text) {
			market.LeaveSpiritFireListing(userID)
			game.LeaveSpiritFireLoadout(userID)
			game.LeaveGardenSellFlow(userID)
			game.LeaveGardenOpenFlow(userID)
		} else if market.HandleSpiritFirePriceReply(bot, msg, text) || game.HandleGardenSellReply(bot, msg, text) {
			return
		}
	}

	routeCommands(bot, msg, session, text)
}

func routeCommands(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState, text string) {
	userID, chatID := msg.From.ID, msg.Chat.ID
	if handleBookRequestPriceAdminMessage(bot, msg, text, session) {
		return
	}

	if telegram.HandleRedPacketNoticeRecoveryCommand(bot, msg, text) {
		return
	}
	if HandleChannelAnnouncementCommand(bot, msg, text) {
		return
	}
	if books.HandleBookAnnouncementRecoveryCommand(bot, msg, text) {
		return
	}

	if HandleCultivationAdminReadOnlyCommand(bot, msg, text) {
		return
	}

	if HandleCultivationAdminWriteCommand(bot, msg, text) {
		return
	}

	if game.HandleSectSecretRealmAdminCommand(bot, msg, text) {
		return
	}

	if game.HandleSpiritFireCommand(bot, msg, text) {
		return
	}

	if game.HandleWorldBossCommand(bot, msg, text) {
		return
	}

	if game.HandleSectSecretRealmCommand(bot, msg, text) {
		return
	}

	if game.HandleSectLotteryCommand(bot, msg, text, session) {
		return
	}

	if game.HandleSectCommand(bot, msg, text) {
		return
	}

	role := storage.GetUserRole(userID)

	if handleCodeCashoutAdminMessage(bot, msg, text, session) {
		return
	}
	if HandleAdminServiceOperations(bot, msg, text, session, role) {
		return
	}

	if account.HandleReferralCommand(bot, msg, text) {
		return
	}

	if market.HandleMarketplaceCommand(bot, msg, text, session) {
		return
	}

	if game.HandleDailyListeningStatCommand(bot, msg, text, role) {
		return
	}

	if activity.HandleLotteryCommand(bot, msg, text, session, role) {
		return
	}

	if !msg.Chat.IsPrivate() && (text == "确认渡劫" || text == "确认代购并渡劫" || text == "取消") {
		groupSession := telegram.FindGroupSession(userID, chatID)
		if groupSession != nil && groupSession.GetStep() == "WAITING_CONFIRM_BREAKTHROUGH" {
			game.HandleBreakthroughConfirmation(bot, msg, groupSession, text)
			return
		}
	}

	if text == "抢" || text == "沾仙气" {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		activity.HandleGrabRedPacket(bot, msg)
		return
	}

	if activity.HandleTreasureHuntCommand(bot, msg, text) {
		return
	}
	if activity.HandleArenaCommand(bot, msg, text) {
		return
	}
	if activity.HandleTribulationCommand(bot, msg, text) || titles.HandleCommand(bot, msg, text) {
		return
	}
	if !msg.Chat.IsPrivate() && (text == "签到" || text == "每日签到") {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		account.HandleUserSignIn(bot, msg)
		return
	}

	// 🌊 核心新增：主动勘测天道大水池进度
	if text == "🌊 天道奖池" || text == "天道奖池" {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)

		var poolCfg model.SystemConfig
		currentPool := 0
		poolAvailable := true
		if err := storage.DB.Where("key = ?", "fusion_pool_points").First(&poolCfg).Error; err == nil {
			if points, parseErr := strconv.Atoi(poolCfg.Value); parseErr == nil {
				currentPool = points
			} else {
				log.Printf("⚠️ 天道奖池配置解析失败: err=%s", textfmt.FormatPlainError(parseErr))
				poolAvailable = false
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			currentPool = 0
		} else {
			log.Printf("⚠️ 天道奖池读取失败: err=%s", textfmt.FormatPlainError(err))
			poolAvailable = false
		}

		progress := float64(currentPool) / 300.0 * 10.0
		bar := ""
		for i := 0; i < 10; i++ {
			if float64(i) < progress {
				bar += "█"
			} else {
				bar += "░"
			}
		}

		progressText := fmt.Sprintf("<code>[%s]</code> <b>%d/300</b>", bar, currentPool)
		if !poolAvailable {
			progressText = "<code>读取失败</code>"
		}
		reply := fmt.Sprintf("🌊 <b>【天道大奖池·实时勘测】</b> 🌊\n\n当前天地灵气汇聚进度：\n%s\n\n💡 <i>当进度达到 300 时，天道将自动降下 30 份全服大红包！</i>\n👉 赶紧去听书精进，或者呼唤老怪出关吧！", progressText)
		if _, err := telegram.SendAutoDelete(bot, telegram.NewHTMLMessage(chatID, reply)); err != nil {
			log.Printf("发送天道奖池状态失败: chat=%d err=%s", chatID, textfmt.FormatTelegramSendError(err))
		}
		return
	}

	if text == "突破" {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		// 🚨 调用全新的天道扫描预检引擎
		game.HandleBreakthroughRequest(bot, msg)
		return
	}
	if text == "斗气榜" || text == "斗气排行榜" {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)

		game.HandleCultivationRank(bot, msg.Chat.ID)
		return
	}

	if text == telegram.UserMenuGardenText || text == "药园" {
		telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		game.HandleGardenEntry(bot, msg)
		return
	}

	if game.HandleGardenSellCommand(bot, msg, text) {
		return
	}

	if handleMenuEntry(bot, msg, text) {
		return
	}

	if handleAdminMenuEntry(bot, msg, text) {
		return
	}
	if handleGroupKeywordReply(bot, msg, text) {
		return
	}

	if !msg.Chat.IsPrivate() {
		if account.IsWealthLeaderboardCommand(text) {
			telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
			account.HandleWealthLeaderboardCommand(bot, msg)
			return
		}
		if strings.HasPrefix(text, "/") {
			safeName := textfmt.TelegramNameMention(userID, storage.GroupName(msg.From), textfmt.TelegramNameMaxUTF16)
			telegram.SendGroupAutoDeleteMessage(bot, chatID, fmt.Sprintf("⚠️ %s 为了保持群内整洁，请**私聊我**执行各项操作指令哦！", safeName))
			telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
		}
		return
	}

	if handleWhitelistCardMessage(bot, msg, text, session) {
		return
	}

	r := privateRequest{bot: bot, msg: msg, session: session, userID: userID, chatID: chatID, text: text, role: role}
	r.routePrivate()
}

func (r privateRequest) routePrivate() {
	bot, msg, session, userID, chatID, text := r.bot, r.msg, r.session, r.userID, r.chatID, r.text
	if isPrivateMenuCommand(text) && session.GetStep() == "IDLE" {
		telegram.ClearSession(userID)
		session = telegram.GetSession(userID)
		r.session = session
		if r.menuReader() || r.menuWallet() || r.menuAccount() || r.menuAdmin() {
			return
		}
	}
	if session.GetStep() == "IDLE" && msg.Chat.IsPrivate() && text != "" && text != "取消" {
		var needInfoReq model.BookRequest
		if err := storage.DB.
			Where("user_id = ? AND status = ?", userID, books.BookRequestStatusNeedInfo).
			Order("last_action_at DESC").
			First(&needInfoReq).Error; err == nil {

			if !books.IsMenuLikeBookRequestReply(text) {
				now := time.Now()
				replyNote, ok := books.ValidateBookRequestNote(text)
				if !ok {
					telegram.SendPlainText(bot, chatID, books.BookRequestNoteInvalidText)
					return
				}

				actorName := textfmt.GetTelegramDisplayName(msg.From)
				updated, err := books.MarkBookRequestUserReplied(storage.DB, needInfoReq, actorName, replyNote, now)
				if err != nil {
					log.Printf("⚠️ 求书用户补充信息写入失败: req=%d user=%d err=%s", needInfoReq.ID, userID, textfmt.FormatPlainError(err))
					telegram.SendPlainText(bot, chatID, "❌ 补充信息提交失败，请稍后再试。")
					return
				}
				if !updated {
					telegram.SendPlainText(bot, chatID, "⚠️ 该求书工单状态已变化，请稍后查看最新状态。")
					return
				}

				telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 已收到你对求书 #%d 的补充信息，已通知接单管理员。", needInfoReq.ID))

				if needInfoReq.AssigneeID != 0 {
					telegram.SendLiteralText(bot, needInfoReq.AssigneeID, fmt.Sprintf(
						"📚 求书 #%d 用户已补充信息：\n\n%s\n\n工单已回到处理中。",
						needInfoReq.ID,
						replyNote,
					))
				}

				// 刷新管理端工单消息文本，避免停留在旧的“需补充信息”状态。
				var refreshedReq model.BookRequest
				if err := storage.DB.Where("id = ?", needInfoReq.ID).First(&refreshedReq).Error; err == nil {
					books.RefreshStoredBookRequestAdminMessage(bot, refreshedReq, false, 0, 0)
				}

				return
			}
		}
	}

	r.dispatch()
}

func prepareBackupConfirmation(bot *tgbotapi.BotAPI, chatID, userID int64, session *telegram.SessionState) {
	if !telegram.RequireSuperAdmin(bot, chatID, userID) {
		telegram.ClearSession(userID)
		return
	}

	reason := storage.AutomaticAdminReason
	if config.AppConfig == nil || config.AppConfig.BackupGroupID == 0 {
		telegram.ReplyText(bot, chatID, "⚠️ 系统环境变量中尚未配置 `BACKUP_GROUP_ID`，无法发送。")
		telegram.ClearSession(userID)
		return
	}

	session.SetTemp("backup_reason", reason)
	session.SetStep("WAITING_CONFIRM_BACKUP")
	telegram.ReplyText(bot, chatID, fmt.Sprintf(
		"⚠️ **手动备份二次确认**\n\n目标：备份群组\n原因：`%s`\n\n备份文件会使用 AES-GCM 加密后发送，请确认备份密钥已妥善保管。\n确认执行请回复：`确认备份`\n取消请回复：`取消`",
		textfmt.EscapeMarkdown(reason),
	))
	telegram.UserSessions.Store(userID, session)

}

func formalAccountConversionText(expireAt time.Time) string {
	if expireAt.IsZero() {
		return "✅ 转正成功。\n\n账号已转为正式用户，永久有效，无需续期。"
	}
	return fmt.Sprintf("✅ 转正成功。\n\n账号已转为正式用户，普通续期卡现已可用。\n当前到期时间：`%s`", expireAt.Format("2006-01-02"))
}
