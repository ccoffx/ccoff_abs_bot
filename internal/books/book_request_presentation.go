package books

import (
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const bookRequestNameMaxUTF16 = 80

func formatBookRequestAdminText(req model.BookRequest) string {
	lastActionText := req.LastActionAt.Format("2006-01-02 15:04")

	assigneeText := "未接单"
	if req.AssigneeID != 0 || req.AssigneeName != "" {
		assigneeText = textfmt.TelegramNameHTMLWithLimit(req.AssigneeID, storage.GroupNameIn(storage.DB, req.AssigneeID, req.AssigneeName), bookRequestNameMaxUTF16)
	}

	text := fmt.Sprintf(
		"📚 求书工单 #%d\n\n"+
			"状态：%s\n"+
			"接单人：%s\n"+
			"最近更新：%s\n\n"+
			"用户：%s\n"+
			"用户ID：%d\n\n"+
			"喜马拉雅链接：\n%s\n\n"+
			"用户备注：\n%s\n\n"+
			"管理员备注：\n%s",
		req.ID,
		bookRequestStatusText(req.Status),
		assigneeText,
		lastActionText,
		textfmt.TelegramNameHTMLWithLimit(req.UserID, storage.GroupNameIn(storage.DB, req.UserID, req.UserName), bookRequestNameMaxUTF16),
		req.UserID,
		html.EscapeString(req.XmlyLink),
		html.EscapeString(DisplayBookRequestText(req.UserNote, "无")),
		html.EscapeString(DisplayBookRequestText(req.AdminNote, "无")),
	)

	if isBookRequestClosedStatus(req.Status) {
		adminName := req.AdminName
		if req.AdminID != 0 {
			adminName = storage.GroupNameIn(storage.DB, req.AdminID, adminName)
		}
		text += fmt.Sprintf(
			"\n\n处理人：%s\n处理时间：%s",
			textfmt.TelegramNameHTMLWithLimit(req.AdminID, DisplayBookRequestText(adminName, "未知管理员"), bookRequestNameMaxUTF16),
			formatBookRequestTime(req.CompletedAt),
		)
	}

	return text
}

func EditBookRequestAdminMessage(bot *tgbotapi.BotAPI, chatID int64, messageID int, req model.BookRequest, removeButtons bool) {
	if bot == nil || chatID == 0 || messageID == 0 {
		return
	}
	edit := tgbotapi.NewEditMessageText(chatID, messageID, formatBookRequestAdminText(req))
	edit.ParseMode = tgbotapi.ModeHTML
	edit.DisableWebPagePreview = true
	if removeButtons {
		emptyMarkup := telegram.NewInlineKeyboardMarkup()
		edit.ReplyMarkup = &emptyMarkup
	} else {
		var keyboard tgbotapi.InlineKeyboardMarkup

		if req.Status == bookRequestStatusPending {
			keyboard = tgbotapi.NewInlineKeyboardMarkup(
				tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData("🤝 接单", fmt.Sprintf("br_claim_%d", req.ID)),
				),
			)
		} else if IsBookRequestOperableStatus(req.Status) {
			keyboard = tgbotapi.NewInlineKeyboardMarkup(
				tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData("✅ 已上传", fmt.Sprintf("br_done_%d", req.ID)),
					tgbotapi.NewInlineKeyboardButtonData("❌ 暂无资源", fmt.Sprintf("br_reject_%d", req.ID)),
				),
				tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData("📝 管理员备注", fmt.Sprintf("br_note_%d", req.ID)),
					tgbotapi.NewInlineKeyboardButtonData("❓ 需补充信息", fmt.Sprintf("br_need_info_%d", req.ID)),
				),
				tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData("🚫 取消工单", fmt.Sprintf("br_cancel_%d", req.ID)),
				),
			)
		} else if isBookRequestUploadedStatus(req.Status) {
			keyboard = tgbotapi.NewInlineKeyboardMarkup(
				tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData("🔄 重新读取候选", fmt.Sprintf("br_ann_refresh_%d", req.ID)),
					tgbotapi.NewInlineKeyboardButtonData("跳过公告", fmt.Sprintf("br_ann_skip_%d", req.ID)),
				),
			)
		}

		if len(keyboard.InlineKeyboard) > 0 {
			edit.ReplyMarkup = &keyboard
		}
	}

	if _, err := bot.Request(edit); err != nil {
		log.Printf("⚠️ 刷新求书工单管理员消息失败: req=%d chat=%d msg=%d err=%s", req.ID, chatID, messageID, textfmt.FormatTelegramSendError(err))
	}
}

func RefreshStoredBookRequestAdminMessage(bot *tgbotapi.BotAPI, req model.BookRequest, removeButtons bool, skipChatID int64, skipMessageID int) {
	if req.AdminChatID == 0 || req.AdminMessageID == 0 {
		return
	}

	if req.AdminChatID == skipChatID && req.AdminMessageID == skipMessageID {
		return
	}

	EditBookRequestAdminMessage(bot, req.AdminChatID, req.AdminMessageID, req, removeButtons)
}

func formatBookRequestUserResultText(req model.BookRequest) string {
	if isBookRequestUploadedStatus(req.Status) {
		return fmt.Sprintf(
			"✅ 你提交的求书已处理完成。\n\n"+
				"喜马拉雅链接：\n%s\n\n"+
				"管理员备注：\n%s\n\n"+
				"请前往 ABS 搜索查看。",
			req.XmlyLink,
			DisplayBookRequestText(req.AdminNote, "无"),
		)
	}

	if req.Status == BookRequestStatusNeedInfo {
		return fmt.Sprintf(
			"❓ 你的求书 #%d 需要补充信息：\n\n%s\n\n请直接回复补充内容。",
			req.ID,
			DisplayBookRequestText(req.AdminNote, "请补充更详细的信息"),
		)
	}

	if req.Status == bookRequestStatusRejected {
		rejectText := fmt.Sprintf(
			"📚 你提交的求书暂时无法处理。\n\n"+
				"喜马拉雅链接：\n%s\n\n"+
				"管理员备注：\n%s",
			req.XmlyLink,
			DisplayBookRequestText(req.AdminNote, "无"),
		)
		if req.RefundedAt != nil && req.CostPaid > 0 {
			rejectText += fmt.Sprintf("\n\n已退还 %d 积分。", req.CostPaid)
		}
		return rejectText
	}

	return fmt.Sprintf(
		"📚 你的求书状态已更新。\n\n"+
			"喜马拉雅链接：\n%s\n\n"+
			"当前状态：%s\n\n"+
			"管理员备注：\n%s",
		req.XmlyLink,
		bookRequestStatusText(req.Status),
		DisplayBookRequestText(req.AdminNote, "无"),
	)
}

func notifyBookRequestAdmins(bot *tgbotapi.BotAPI, req model.BookRequest) {
	adminIDs := collectBookRequestAdminIDs()

	if len(adminIDs) == 0 {
		log.Printf("⚠️ 新求书工单 #%d 创建成功，但没有找到可通知的管理员", req.ID)
		return
	}

	adminText := formatBookRequestAdminText(req)

	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🤝 接单", fmt.Sprintf("br_claim_%d", req.ID)),
		),
	)

	for adminID := range adminIDs {
		msg := telegram.NewHTMLMessage(adminID, adminText)
		msg.DisableWebPagePreview = true
		msg.ReplyMarkup = keyboard

		sentMsg, err := telegram.SendAutoDeleteLiteral(bot, msg)
		if err != nil {
			log.Printf("⚠️ 求书工单通知管理员失败: req=%d admin=%d err=%s", req.ID, adminID, textfmt.FormatTelegramSendError(err))
			continue
		}

		// 保存第一条成功发送的管理员工单消息
		if req.AdminChatID == 0 && req.AdminMessageID == 0 {
			if err := recordBookRequestAdminMessageID(storage.DB, &req, sentMsg.Chat.ID, sentMsg.MessageID); err != nil {
				log.Printf("⚠️ 求书工单管理员消息ID记录失败: req=%d chat=%d msg=%d err=%s", req.ID, sentMsg.Chat.ID, sentMsg.MessageID, textfmt.FormatPlainError(err))
			}
		}
	}
}

func HandleBookRequestStart(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) {
	if msg == nil || msg.From == nil {
		return
	}

	if !hasActiveAbsAccount(msg.From.ID) {
		telegram.SendPlainText(bot, msg.Chat.ID,
			"📚 求书功能仅限当前有效的 ABS 用户使用。\n\n"+
				"请先注册 / 绑定 ABS 账号，或完成续期后再提交求书。",
		)
		return
	}

	limitMsg := checkBookRequestLimits(msg.From.ID)
	if limitMsg != "" {
		telegram.SendPlainText(bot, msg.Chat.ID, "⚠️ "+limitMsg)
		return
	}

	session.SetStep("WAITING_BOOK_LINK")
	telegram.UserSessions.Store(msg.From.ID, session)

	planText := "提交费用以确认页为准。"
	if _, plan, err := loadBookRequestUserPlan(storage.DB, msg.From.ID, time.Now()); err == nil {
		planText = bookRequestPlanText(plan)
	}

	telegram.SendPlainText(bot, msg.Chat.ID,
		"📚 求书提交\n\n"+
			planText+"\n\n"+
			"请发送喜马拉雅链接。\n\n"+
			"要求："+BookRequestLinkRequirementText+"。\n\n"+
			("发送“"+textfmt.Copyable("取消")+"”可退出。"),
	)
}

func ShowMyBookRequests(bot *tgbotapi.BotAPI, chatID int64, userID int64) {
	if !hasActiveAbsAccount(userID) {
		telegram.SendPlainText(bot, chatID,
			"📋 我的求书功能仅限当前有效的 ABS 用户使用。\n\n"+
				"请先注册 / 绑定 ABS 账号，或完成续期后再查看求书记录。",
		)
		return
	}

	var reqs []model.BookRequest
	if err := storage.DB.Where("user_id = ?", userID).
		Order("created_at DESC").
		Limit(5).
		Find(&reqs).Error; err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询求书记录失败，请稍后再试。")
		return
	}

	if len(reqs) == 0 {
		telegram.SendPlainText(bot, chatID, "📋 你还没有提交过求书。")
		return
	}
	var b strings.Builder
	b.WriteString("📋 我的求书记录\n")
	b.WriteString("以下显示最近 5 条：\n\n")

	names := storage.LoadGroupNames(storage.DB, reqs, func(req model.BookRequest) int64 { return req.AssigneeID })
	for _, req := range reqs {
		lastActionText := req.LastActionAt.Format("2006-01-02 15:04")

		assigneeText := "未接单"
		if req.AssigneeID != 0 || req.AssigneeName != "" {
			assigneeText = textfmt.TelegramNameHTMLWithLimit(req.AssigneeID, names.Or(req.AssigneeID, req.AssigneeName), bookRequestNameMaxUTF16)
		}

		b.WriteString(fmt.Sprintf("#%d  %s\n", req.ID, bookRequestStatusText(req.Status)))
		b.WriteString(fmt.Sprintf("接单人：%s\n", assigneeText))
		b.WriteString(fmt.Sprintf("最近更新：%s\n", lastActionText))
		b.WriteString("喜马拉雅链接：\n")
		b.WriteString(html.EscapeString(req.XmlyLink))
		b.WriteString("\n")
		b.WriteString("用户备注：\n")
		b.WriteString(html.EscapeString(DisplayBookRequestText(req.UserNote, "无")))
		b.WriteString("\n")
		b.WriteString("管理员备注：\n")
		b.WriteString(html.EscapeString(DisplayBookRequestText(req.AdminNote, "无")))
		b.WriteString("\n\n")
	}

	msg := telegram.NewHTMLMessage(chatID, b.String())

	// 待接单的工单提供取消入口（二次点击确认，确认后退还创建时扣除的积分）。
	cancelRows, err := buildBookRequestUserCancelRows(userID)
	if err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询求书取消入口失败，请稍后再试。")
		return
	}
	if len(cancelRows) > 0 {
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(cancelRows...)
	}

	if _, err := telegram.SendAutoDeleteLiteral(bot, msg); err != nil {
		log.Printf("⚠️ 发送我的求书记录失败: user=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
	}
}

func ShowPendingBookRequests(bot *tgbotapi.BotAPI, chatID int64) {
	var reqs []model.BookRequest

	if err := storage.DB.
		Where("status = ?", bookRequestStatusPending).
		Order("created_at ASC").
		Limit(20).
		Find(&reqs).Error; err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询待处理求书失败。")
		return
	}

	if len(reqs) == 0 {
		telegram.SendPlainText(bot, chatID, "📚 当前没有待处理求书工单。")
		return
	}

	var builder strings.Builder
	builder.WriteString("📚 待接单求书工单\n\n")

	rows := make([][]tgbotapi.InlineKeyboardButton, 0)
	names := storage.LoadGroupNames(storage.DB, reqs, func(req model.BookRequest) int64 { return req.UserID })

	for _, req := range reqs {
		builder.WriteString(fmt.Sprintf(
			"#%d\n用户：%s\n提交时间：%s\n\n",
			req.ID,
			textfmt.TelegramNameMention(req.UserID, names.Or(req.UserID, req.UserName), bookRequestNameMaxUTF16),
			req.CreatedAt.Format("2006-01-02 15:04"),
		))

		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(
				fmt.Sprintf("查看 / 处理 #%d", req.ID),
				fmt.Sprintf("br_view_%d", req.ID),
			),
		))
	}

	builder.WriteString(fmt.Sprintf("\n共 %d 条待处理工单。", len(reqs)))

	msg := tgbotapi.NewMessage(chatID, builder.String())
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)

	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("⚠️ 发送待处理求书列表失败: err=%s", textfmt.FormatTelegramSendError(err))
	}
}

func ShowMyClaimedBookRequests(bot *tgbotapi.BotAPI, chatID int64, adminID int64) {
	var reqs []model.BookRequest

	if err := storage.DB.
		Where("assignee_id = ? AND status IN ?", adminID, BookRequestOperableStatuses()).
		Order("last_action_at DESC").
		Limit(20).
		Find(&reqs).Error; err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询我的处理工单失败。")
		return
	}

	if len(reqs) == 0 {
		telegram.SendPlainText(bot, chatID, "📚 你当前没有正在处理的求书工单。")
		return
	}

	var builder strings.Builder
	builder.WriteString("📚 我的处理工单\n\n")

	rows := make([][]tgbotapi.InlineKeyboardButton, 0)
	names := storage.LoadGroupNames(storage.DB, reqs, func(req model.BookRequest) int64 { return req.UserID })

	for _, req := range reqs {
		lastActionText := req.LastActionAt.Format("2006-01-02 15:04")

		builder.WriteString(fmt.Sprintf(
			"#%d  %s\n用户：%s\n最近更新：%s\n\n",
			req.ID,
			bookRequestStatusText(req.Status),
			textfmt.TelegramNameMention(req.UserID, names.Or(req.UserID, req.UserName), bookRequestNameMaxUTF16),
			lastActionText,
		))

		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(
				fmt.Sprintf("查看 / 处理 #%d", req.ID),
				fmt.Sprintf("br_view_%d", req.ID),
			),
		))
	}

	msg := tgbotapi.NewMessage(chatID, builder.String())
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)

	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("⚠️ 发送我的处理工单失败: admin=%d err=%s", adminID, textfmt.FormatTelegramSendError(err))
	}
}

func sendBookRequestDetail(bot *tgbotapi.BotAPI, chatID int64, req model.BookRequest) {
	msg := telegram.NewHTMLMessage(chatID, formatBookRequestAdminText(req))
	msg.DisableWebPagePreview = true
	if req.Status == bookRequestStatusPending {
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🤝 接单", fmt.Sprintf("br_claim_%d", req.ID)),
			),
		)
	} else if IsBookRequestOperableStatus(req.Status) {
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("✅ 已上传", fmt.Sprintf("br_done_%d", req.ID)),
				tgbotapi.NewInlineKeyboardButtonData("❌ 暂无资源", fmt.Sprintf("br_reject_%d", req.ID)),
			),
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("📝 管理员备注", fmt.Sprintf("br_note_%d", req.ID)),
				tgbotapi.NewInlineKeyboardButtonData("❓ 需补充信息", fmt.Sprintf("br_need_info_%d", req.ID)),
			),
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🚫 取消工单", fmt.Sprintf("br_cancel_%d", req.ID)),
			),
		)
	} else if isBookRequestUploadedStatus(req.Status) {
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🔄 重新读取候选", fmt.Sprintf("br_ann_refresh_%d", req.ID)),
				tgbotapi.NewInlineKeyboardButtonData("跳过公告", fmt.Sprintf("br_ann_skip_%d", req.ID)),
			),
		)
	}

	if _, err := telegram.SendAutoDeleteLiteral(bot, msg); err != nil {
		log.Printf("⚠️ 发送求书详情失败: req=%d err=%s", req.ID, textfmt.FormatTelegramSendError(err))
	}
}

const (
	bookRequestConfirmationTitle  = "📚 请确认求书信息：\n\n"
	bookRequestPriceChangedNotice = "求书价格已更新，请核对后重新确认。\n\n"
)

func IsBookRequestConfirmationMessage(text string) bool {
	return strings.HasPrefix(strings.TrimPrefix(text, bookRequestPriceChangedNotice), bookRequestConfirmationTitle)
}

func PreviewBookRequest(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) {
	price, err := BookRequestPrice(storage.DB)
	if err != nil {
		log.Printf("⚠️ 求书价格读取失败: user=%d err=%s", msg.From.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 暂时无法读取求书价格，请稍后重新发送链接。")
		return
	}
	sendBookRequestConfirmation(bot, msg, session, price)
}

func sendBookRequestConfirmation(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState, price int) {
	quotedPrice := strconv.Itoa(price)
	command, notice := BookRequestConfirmCommand, ""
	previousPrice := session.GetTemp("book_quoted_price")
	if previousPrice != "" {
		priceChanged := previousPrice != quotedPrice
		if priceChanged || session.GetTemp("book_confirm_command") == BookRequestConfirmCommand+" "+previousPrice {
			command += " " + quotedPrice
		}
		if priceChanged {
			notice = bookRequestPriceChangedNotice
		}
	}
	preview := tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf(
		"%s%s喜马拉雅链接：\n%s\n\n用户备注：\n%s\n本次求书：%s。\n\n确认提交请直接回复这条消息：%s\n重新填写请回复：%s\n取消请回复：%s",
		notice, bookRequestConfirmationTitle, session.GetTemp("book_xmly_link"), DisplayBookRequestText(session.GetTemp("book_user_note"), "无"),
		bookRequestPriceText(price), textfmt.Copyable(command), textfmt.Copyable("重新填写"), textfmt.Copyable("取消"),
	))
	preview.ReplyMarkup = tgbotapi.ForceReply{ForceReply: true}
	sent, err := telegram.SendAutoDelete(bot, preview)
	if err != nil {
		log.Printf("⚠️ 求书确认消息发送失败: user=%d err=%s", msg.From.ID, textfmt.FormatTelegramSendError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 求书确认消息发送失败，请重试上一步。")
		return
	}
	session.SetTemp("book_quoted_price", quotedPrice)
	session.SetTemp("book_confirm_command", command)
	session.SetTemp("book_confirm_message_id", strconv.Itoa(sent.MessageID))
	session.SetStep("WAITING_BOOK_CONFIRM")
	telegram.UserSessions.Store(msg.From.ID, session)
}

func SubmitBookRequest(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) {
	if msg == nil || msg.From == nil {
		return
	}

	const accountInactiveText = "📚 求书提交失败。\n\n该功能仅限当前有效的 ABS 用户使用，请先注册 / 绑定 ABS 账号，或完成续期后再提交。"
	if !hasActiveAbsAccount(msg.From.ID) {
		telegram.SendPlainText(bot, msg.Chat.ID, accountInactiveText)
		telegram.ClearSession(msg.From.ID)
		return
	}

	xmlyLink := session.GetTemp("book_xmly_link")
	userNote := session.GetTemp("book_user_note")
	userName := textfmt.GetTelegramDisplayName(msg.From)
	quotedPrice, err := strconv.Atoi(session.GetTemp("book_quoted_price"))
	if err != nil {
		PreviewBookRequest(bot, msg, session)
		return
	}

	now := time.Now()
	req := model.BookRequest{
		UserID:       msg.From.ID,
		UserName:     userName,
		XmlyLink:     xmlyLink,
		UserNote:     userNote,
		Status:       bookRequestStatusPending,
		LastActionAt: now,
	}

	limitMsg, err := createBookRequestWithinLimits(&req, now, quotedPrice)
	if err != nil {
		if errors.Is(err, errBookRequestPriceChanged) {
			sendBookRequestConfirmation(bot, msg, session, req.CostPaid)
			return
		}
		if errors.Is(err, errBookRequestAccountInactive) {
			telegram.SendPlainText(bot, msg.Chat.ID, accountInactiveText)
			telegram.ClearSession(msg.From.ID)
			return
		}
		if errors.Is(err, storage.ErrPointsNotEnough) {
			telegram.SendPlainText(bot, msg.Chat.ID, "❌ 积分不足，无法提交求书工单。")
			telegram.ClearSession(msg.From.ID)
			return
		}
		log.Printf("❌ 创建求书工单失败: user=%d err=%s", msg.From.ID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, msg.Chat.ID, "❌ 提交失败，请稍后再试。")
		telegram.ClearSession(msg.From.ID)
		return
	}
	if limitMsg != "" {
		telegram.SendPlainText(bot, msg.Chat.ID, "⚠️ "+limitMsg)
		telegram.ClearSession(msg.From.ID)
		return
	}

	notifyBookRequestAdmins(bot, req)

	telegram.SendPlainText(bot, msg.Chat.ID,
		fmt.Sprintf(
			"✅ 求书已提交，工单编号：#%d\n\n管理员处理后，你会收到通知。",
			req.ID,
		),
	)

	telegram.ClearSession(msg.From.ID)
}
