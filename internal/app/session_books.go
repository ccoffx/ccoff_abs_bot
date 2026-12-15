package app

import (
	"fmt"
	"log"
	"strconv"
	"time"

	"gorm.io/gorm"

	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleBookLink() {
	bot := r.bot
	session := r.session
	chatID := r.chatID
	text := r.text
	xmlyLink, ok := books.ValidateXmlyLink(text)
	if !ok {
		telegram.SendPlainText(bot, chatID, "❌ 链接格式不正确。\n\n"+books.BookRequestLinkRequirementText+"。\n请打开专辑首页后复制完整链接。")
		return
	}

	session.SetTemp("book_xmly_link", xmlyLink)
	session.SetTemp("book_user_note", "")
	r.handleBookUserNote()
}

func (r privateRequest) handleBookUserNote() {
	bot := r.bot
	msg := r.msg
	session := r.session
	session.SetTemp("book_user_note", "")
	books.PreviewBookRequest(bot, msg, session)
}

func (r privateRequest) handleBookConfirm() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	command := session.GetTemp("book_confirm_command")
	if command == "" {
		command = books.BookRequestConfirmCommand
	}
	if (text == command || text == "重新填写") && rejectStaleBookRequestReply(bot, msg, session) {
		return
	}
	if text == command {
		if msg.ReplyToMessage == nil || session.GetTemp("book_confirm_message_id") == "" {
			telegram.SendPlainText(bot, chatID, "请直接回复最新的求书确认消息，发送 "+textfmt.Copyable(command)+"。")
			return
		}
		books.SubmitBookRequest(bot, msg, session)
		return
	}

	if text == "重新填写" {
		session.SetStep("WAITING_BOOK_LINK")
		session.SetTemp("book_xmly_link", "")
		session.SetTemp("book_user_note", "")
		telegram.UserSessions.Store(userID, session)

		telegram.SendPlainText(bot, chatID,
			"📚 请重新发送喜马拉雅链接。\n\n"+
				"要求："+books.BookRequestLinkRequirementText+"。",
		)
		return
	}

	telegram.SendPlainText(bot, chatID, "请直接回复最新的求书确认消息，发送 "+textfmt.Copyable(command)+"。也可发送 "+textfmt.Copyable("重新填写")+" 或取消。")
}

func (r privateRequest) handleBookCancelReason() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if text != "确认取消求书" {
		telegram.SendPlainText(bot, chatID, "请回复“确认取消求书”，或取消。")
		return
	}
	if !books.IsBookRequestAdmin(userID) {
		telegram.SendPlainText(bot, chatID, "❌ 权限不足。")
		telegram.ClearSession(userID)
		return
	}

	cancelReason := storage.AutomaticAdminReason

	reqIDRaw := session.GetTemp("book_cancel_req_id")
	reqID64, err := strconv.ParseUint(reqIDRaw, 10, 64)
	if err != nil || reqID64 == 0 {
		telegram.SendPlainText(bot, chatID, "❌ 工单编号异常，请重新操作。")
		telegram.ClearSession(userID)
		return
	}

	reqID := uint(reqID64)
	adminName := textfmt.GetTelegramDisplayName(msg.From)

	currentReq, found, err := books.LoadBookRequestByID(storage.DB, reqID, "cancel reason input")
	if err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询工单失败，请稍后再试。")
		return
	}
	if !found {
		telegram.SendPlainText(bot, chatID, "❌ 工单不存在，请重新操作。")
		telegram.ClearSession(userID)
		return
	}

	if !books.IsBookRequestOperableStatus(currentReq.Status) {
		telegram.SendPlainText(bot, chatID, "⚠️ 该工单当前不能取消。")
		telegram.ClearSession(userID)
		return
	}

	if !books.CanOperateBookRequest(currentReq, userID) {
		telegram.SendPlainText(bot, chatID, "❌ 只有接单人或超级管理员可以取消该工单。")
		telegram.ClearSession(userID)
		return
	}

	now := time.Now()
	oldStatus := currentReq.Status

	cancelled := false
	refunded := 0
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.BookRequest{}).
			Where("id = ? AND status IN ?", reqID, books.BookRequestOperableStatuses()).
			Updates(map[string]interface{}{
				"status":         books.BookRequestStatusCancelled,
				"admin_id":       userID,
				"admin_name":     adminName,
				"last_action_at": &now,
				"completed_at":   &now,
			})
		if res.Error != nil {
			return fmt.Errorf("book request cancel update failed: %s", textfmt.FormatPlainError(res.Error))
		}
		if res.RowsAffected == 0 {
			return nil
		}
		cancelled = true

		amount, err := books.RefundBookRequestInTx(tx, &currentReq, userID, adminName, "cancelled by admin: "+cancelReason, now)
		if err != nil {
			return err
		}
		refunded = amount

		if err := books.CreateBookRequestLogInTx(tx, reqID, userID, adminName, "cancel", oldStatus, books.BookRequestStatusCancelled, cancelReason); err != nil {
			return err
		}
		return storage.WriteAuditLogInTx(tx, userID, "CANCEL_BOOK_REQUEST", fmt.Sprintf("%d", reqID), 0, "admin cancelled book request; reason="+cancelReason)
	})
	if err != nil {
		log.Printf("book request cancel failed: req=%d admin=%d err=%s", reqID, userID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "❌ 取消工单失败，请稍后再试。")
		return
	}

	if !cancelled {
		telegram.SendPlainText(bot, chatID, "⚠️ 该工单状态已变化，无法取消，请查看最新状态。")
		telegram.ClearSession(userID)
		return
	}

	var updatedReq model.BookRequest
	adminMsgChatID := int64(0)
	adminMsgID := 0
	if err := books.ReloadBookRequestAfterFinish(storage.DB, &updatedReq, reqID, books.BookRequestStatusCancelled, userID, adminName, now); err == nil {
		chatIDRaw := session.GetTemp("book_cancel_chat_id")
		msgIDRaw := session.GetTemp("book_cancel_message_id")

		chatID64, chatParseErr := strconv.ParseInt(chatIDRaw, 10, 64)
		msgID64, msgParseErr := strconv.ParseInt(msgIDRaw, 10, 64)
		if chatParseErr == nil && msgParseErr == nil {
			adminMsgChatID = chatID64
			adminMsgID = int(msgID64)
		}

		if adminMsgChatID != 0 && adminMsgID != 0 {
			books.EditBookRequestAdminMessage(bot, adminMsgChatID, adminMsgID, updatedReq, true)
		}
		books.RefreshStoredBookRequestAdminMessage(bot, updatedReq, true, adminMsgChatID, adminMsgID)
	}

	refundText := "本次取消未产生积分退还。"
	if refunded > 0 {
		refundText = fmt.Sprintf("已退还 %d 积分。", refunded)
	}
	telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 已取消求书工单 #%d，%s", reqID, refundText))
	telegram.SendPlainText(bot, updatedReq.UserID, fmt.Sprintf(
		"📚 你的求书 #%d 已被管理员取消。\n\n原因：%s\n\n%s",
		reqID,
		cancelReason,
		refundText,
	))
	telegram.ClearSession(userID)
}

func (r privateRequest) handleBookAdminNote() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !books.IsBookRequestAdmin(userID) {
		telegram.SendPlainText(bot, chatID, "❌ 权限不足。")
		telegram.ClearSession(userID)
		return
	}

	adminNote, ok := books.ValidateBookRequestNote(text)
	if !ok {
		telegram.SendPlainText(bot, chatID, books.BookRequestNoteInvalidText)
		return
	}
	if adminNote == "" {
		telegram.SendPlainText(bot, chatID, "❌ 管理员备注不能为空，请重新发送，或发送“"+textfmt.Copyable("取消")+"”退出。")
		return
	}

	reqIDRaw := session.GetTemp("book_admin_note_req_id")
	reqID64, err := strconv.ParseUint(reqIDRaw, 10, 64)
	if err != nil || reqID64 == 0 {
		telegram.SendPlainText(bot, chatID, "❌ 工单编号异常，请重新操作。")
		telegram.ClearSession(userID)
		return
	}

	reqID := uint(reqID64)
	adminName := textfmt.GetTelegramDisplayName(msg.From)

	currentReq, found, err := books.LoadBookRequestByID(storage.DB, reqID, "admin note input")
	if err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询工单失败，请稍后再试。")
		return
	}
	if !found {
		telegram.SendPlainText(bot, chatID, "❌ 工单不存在，请重新操作。")
		telegram.ClearSession(userID)
		return
	}

	if !books.IsBookRequestOperableStatus(currentReq.Status) {
		telegram.SendPlainText(bot, chatID, "⚠️ 该工单当前不能添加备注。")
		telegram.ClearSession(userID)
		return
	}

	if !books.CanOperateBookRequest(currentReq, userID) {
		telegram.SendPlainText(bot, chatID, "❌ 只有接单人或超级管理员可以备注该工单。")
		telegram.ClearSession(userID)
		return
	}

	now := time.Now()

	noteSaved := false
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.BookRequest{}).
			Where("id = ? AND status IN ?", reqID, books.BookRequestOperableStatuses()).
			Updates(map[string]interface{}{
				"admin_note":     adminNote,
				"admin_id":       userID,
				"admin_name":     adminName,
				"last_action_at": &now,
			})
		if res.Error != nil {
			return fmt.Errorf("book request admin note update failed: %s", textfmt.FormatPlainError(res.Error))
		}
		if res.RowsAffected == 0 {
			return nil
		}
		noteSaved = true
		if err := books.CreateBookRequestLogInTx(tx, reqID, userID, adminName, "admin_note", currentReq.Status, currentReq.Status, adminNote); err != nil {
			return err
		}
		return storage.WriteAuditLogInTx(tx, userID, "BOOK_REQUEST_ADMIN_NOTE", fmt.Sprintf("%d", reqID), 0, "admin added book request note")
	})
	if err != nil {
		log.Printf("book request admin note failed: req=%d admin=%d err=%s", reqID, userID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "\u274c \u4fdd\u5b58\u5907\u6ce8\u5931\u8d25\uff0c\u8bf7\u7a0d\u540e\u518d\u8bd5\u3002")
		return
	}

	if !noteSaved {
		telegram.SendPlainText(bot, chatID, "\u26a0\ufe0f \u8be5\u5de5\u5355\u4e0d\u5b58\u5728\u6216\u5df2\u5904\u7406\uff0c\u65e0\u6cd5\u7ee7\u7eed\u6dfb\u52a0\u5907\u6ce8\u3002")
		telegram.ClearSession(userID)
		return
	}

	var updatedReq model.BookRequest
	if err := books.ReloadBookRequestAfterAdminNote(storage.DB, &updatedReq, reqID, adminNote, userID, adminName, now); err == nil {
		adminMsgChatIDRaw := session.GetTemp("book_admin_note_chat_id")
		adminMsgIDRaw := session.GetTemp("book_admin_note_message_id")

		adminMsgChatID, chatParseErr := strconv.ParseInt(adminMsgChatIDRaw, 10, 64)
		adminMsgID64, msgParseErr := strconv.ParseInt(adminMsgIDRaw, 10, 64)
		if chatParseErr != nil || msgParseErr != nil || adminMsgChatID == 0 || adminMsgID64 == 0 {
			adminMsgChatID = 0
			adminMsgID64 = 0
		}
		currentMsgID := int(adminMsgID64)

		if adminMsgChatID != 0 && currentMsgID != 0 {
			books.EditBookRequestAdminMessage(bot, adminMsgChatID, currentMsgID, updatedReq, false)
		}

		books.RefreshStoredBookRequestAdminMessage(bot, updatedReq, false, adminMsgChatID, currentMsgID)
	}

	telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 已保存求书工单 #%d 的管理员备注，原工单消息已刷新。", reqID))
	telegram.ClearSession(userID)
}

func (r privateRequest) handleBookNeedInfoNote() {
	bot := r.bot
	msg := r.msg
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if !books.IsBookRequestAdmin(userID) {
		telegram.SendPlainText(bot, chatID, "❌ 权限不足。")
		telegram.ClearSession(userID)
		return
	}

	needInfoNote, ok := books.ValidateBookRequestNote(text)
	if !ok {
		telegram.SendPlainText(bot, chatID, books.BookRequestNoteInvalidText)
		return
	}
	if needInfoNote == "" {
		telegram.SendPlainText(bot, chatID, "❌ 补充信息说明不能为空，请重新发送，或发送“"+textfmt.Copyable("取消")+"”退出。")
		return
	}

	reqIDRaw := session.GetTemp("book_need_info_req_id")
	reqID64, err := strconv.ParseUint(reqIDRaw, 10, 64)
	if err != nil || reqID64 == 0 {
		telegram.SendPlainText(bot, chatID, "❌ 工单编号异常，请重新操作。")
		telegram.ClearSession(userID)
		return
	}

	reqID := uint(reqID64)

	currentReq, found, err := books.LoadBookRequestByID(storage.DB, reqID, "need info input")
	if err != nil {
		telegram.SendPlainText(bot, chatID, "❌ 查询工单失败，请稍后再试。")
		return
	}
	if !found {
		telegram.SendPlainText(bot, chatID, "❌ 工单不存在，请重新操作。")
		telegram.ClearSession(userID)
		return
	}

	if !books.IsBookRequestOperableStatus(currentReq.Status) {
		telegram.SendPlainText(bot, chatID, "⚠️ 该工单当前不能要求补充信息。")
		telegram.ClearSession(userID)
		return
	}

	if !books.CanOperateBookRequest(currentReq, userID) {
		telegram.SendPlainText(bot, chatID, "❌ 只有接单人或超级管理员可以操作该工单。")
		telegram.ClearSession(userID)
		return
	}

	now := time.Now()
	adminName := textfmt.GetTelegramDisplayName(msg.From)
	needInfoSaved := false
	err = storage.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.BookRequest{}).
			Where("id = ? AND status IN ?", reqID, books.BookRequestOperableStatuses()).
			Updates(map[string]interface{}{
				"status":     books.BookRequestStatusNeedInfo,
				"admin_note": needInfoNote,
				"admin_id":   userID,
				"admin_name": adminName,
				// 接管语义：要求补充信息的管理员成为当前接单人，
				// 保证用户补充后通知发到实际跟进人（canOperateBookRequest 同样按 assignee 判定）。
				"assignee_id":     userID,
				"assignee_name":   adminName,
				"last_action_at":  &now,
				"remind_count":    0,
				"remind_retry_at": nil,
			})
		if res.Error != nil {
			return fmt.Errorf("book request need info update failed: %s", textfmt.FormatPlainError(res.Error))
		}
		if res.RowsAffected == 0 {
			return nil
		}
		needInfoSaved = true
		if err := books.CreateBookRequestLogInTx(tx, reqID, userID, adminName, "need_info", currentReq.Status, books.BookRequestStatusNeedInfo, needInfoNote); err != nil {
			return err
		}
		return storage.WriteAuditLogInTx(tx, userID, "BOOK_REQUEST_NEED_INFO", fmt.Sprintf("%d", reqID), 0, "admin requested book request info")
	})
	if err != nil {
		log.Printf("book request need info failed: req=%d admin=%d err=%s", reqID, userID, textfmt.FormatPlainError(err))
		telegram.SendPlainText(bot, chatID, "\u274c \u8bbe\u7f6e\u8865\u5145\u4fe1\u606f\u5931\u8d25\uff0c\u8bf7\u7a0d\u540e\u518d\u8bd5\u3002")
		return
	}
	if !needInfoSaved {
		telegram.SendPlainText(bot, chatID, "\u26a0\ufe0f \u8be5\u5de5\u5355\u72b6\u6001\u5df2\u53d8\u5316\uff0c\u8bf7\u7a0d\u540e\u67e5\u770b\u6700\u65b0\u72b6\u6001\u3002")
		telegram.ClearSession(userID)
		return
	}

	var updatedReq model.BookRequest
	if err := books.ReloadBookRequestAfterNeedInfo(storage.DB, &updatedReq, reqID, needInfoNote, userID, adminName, now); err == nil {
		adminMsgChatIDRaw := session.GetTemp("book_need_info_chat_id")
		adminMsgIDRaw := session.GetTemp("book_need_info_message_id")

		adminMsgChatID, chatParseErr := strconv.ParseInt(adminMsgChatIDRaw, 10, 64)
		adminMsgID64, msgParseErr := strconv.ParseInt(adminMsgIDRaw, 10, 64)
		if chatParseErr != nil || msgParseErr != nil || adminMsgChatID == 0 || adminMsgID64 == 0 {
			adminMsgChatID = 0
			adminMsgID64 = 0
		}
		currentMsgID := int(adminMsgID64)

		if adminMsgChatID != 0 && currentMsgID != 0 {
			books.EditBookRequestAdminMessage(bot, adminMsgChatID, currentMsgID, updatedReq, false)
		}

		books.RefreshStoredBookRequestAdminMessage(bot, updatedReq, false, adminMsgChatID, currentMsgID)

		telegram.SendLiteralText(bot, updatedReq.UserID, fmt.Sprintf(
			"❓ 你的求书 #%d 需要补充信息：\n\n%s\n\n请直接回复补充内容，系统会通知接单管理员。",
			updatedReq.ID,
			needInfoNote,
		))
	}

	telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 已将求书工单 #%d 设置为需要用户补充信息。", reqID))
	telegram.ClearSession(userID)

}
