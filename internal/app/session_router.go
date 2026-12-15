package app

import (
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/telegram"
)

type privateRequest struct {
	bot            *tgbotapi.BotAPI
	msg            *tgbotapi.Message
	session        *telegram.SessionState
	userID, chatID int64
	text, role     string
}

func (r privateRequest) dispatch() {
	switch r.session.GetStep() {
	case "WAITING_CONFIRM_SECT_HORN":
		game.HandleSectHornSession(r.bot, r.msg, r.session, r.text)
	case "WAITING_BOOK_LINK":
		r.handleBookLink()
	case "WAITING_BOOK_USER_NOTE":
		r.handleBookUserNote()
	case "WAITING_BOOK_CONFIRM":
		r.handleBookConfirm()
	case "WAITING_BOOK_CANCEL_REASON":
		r.handleBookCancelReason()
	case "WAITING_BOOK_ADMIN_NOTE":
		r.handleBookAdminNote()
	case "WAITING_BOOK_NEED_INFO_NOTE":
		r.handleBookNeedInfoNote()
	case "WAITING_SET_INVITE_PRICE":
		r.handleSetInvitePrice()
	case "WAITING_SET_INVITE_PRICE_REASON":
		r.handleSetInvitePriceReason()
	case "WAITING_CONFIRM_SET_INVITE_PRICE":
		r.handleConfirmSetInvitePrice()
	case "WAITING_CONFIRM_BREAKTHROUGH":
		r.handleConfirmBreakthrough()
	case codeCashoutInputStep:
		r.handleCodeCashoutInput()
	case codeCashoutConfirmStep:
		r.handleCodeCashoutConfirm()
	case "WAITING_CONFIRM_BLIND_BOX":
		r.handleConfirmBlindBox()
	case "WAITING_SHOP_BUY":
		r.handleShopBuy()
	case "WAITING_CONFIRM_SHOP_BUY":
		r.handleConfirmShopBuy()
	case "WAITING_INVENTORY_ACTION":
		r.handleInventoryAction()
	case "WAITING_CONFIRM_USE_ITEM":
		r.handleConfirmUseItem()
	case "WAITING_SET_RENEW_PRICE":
		r.handleSetRenewPrice()
	case "WAITING_SET_RENEW_PRICE_REASON":
		r.handleSetRenewPriceReason()
	case "WAITING_CONFIRM_SET_RENEW_PRICE":
		r.handleConfirmSetRenewPrice()
	case "WAITING_EXCHANGE_CHOICE":
		r.handleExchangeChoice()
	case "WAITING_EXCHANGE_RENEW_USE_CONFIRM":
		r.handleExchangeRenewUseConfirm()
	case "WAITING_EXCHANGE_INVITE_USE_CONFIRM":
		r.handleExchangeInviteUseConfirm()
	case "WAITING_RED_POINTS":
		r.handleRedPoints()
	case "WAITING_RED_COUNT":
		r.handleRedCount()
	case "WAITING_PROMOTE_ID":
		r.handlePromoteId()
	case "WAITING_PROMOTE_REASON":
		r.handlePromoteReason()
	case "WAITING_CONFIRM_PROMOTE":
		r.handleConfirmPromote()
	case "WAITING_WHITELIST_ID":
		r.handleWhitelistId()
	case "WAITING_WHITELIST_REASON":
		r.handleWhitelistReason()
	case "WAITING_CONFIRM_WHITELIST":
		r.handleConfirmWhitelist()
	case "WAITING_SET_SERVER_LINES":
		r.handleSetServerLines()
	case "WAITING_SET_SERVER_LINES_REASON":
		r.handleSetServerLinesReason()
	case "WAITING_CONFIRM_SET_SERVER_LINES":
		r.handleConfirmSetServerLines()
	case "WAITING_BACKUP_REASON":
		r.handleBackupReason()
	case "WAITING_CONFIRM_BACKUP":
		r.handleConfirmBackup()
	case "WAITING_MANAGE_POINTS_ID":
		r.handleManagePointsId()
	case "WAITING_MANAGE_POINTS_VAL":
		r.handleManagePointsVal()
	case "WAITING_MANAGE_POINTS_REASON":
		r.handleManagePointsReason()
	case "WAITING_CONFIRM_MANAGE_POINTS":
		r.handleConfirmManagePoints()
	case "WAITING_REG_USER":
		r.handleRegUser()
	case "WAITING_REG_INVITE":
		r.handleRegInvite()
	case "WAITING_TRIAL_FORMAL_INVITE":
		r.handleTrialFormalInvite()
	case "WAITING_REG_SEC_CODE":
		r.handleRegSecCode()
	case "WAITING_REG_PASS":
		r.handleRegPass()
	case "WAITING_BIND_USER":
		r.handleBindUser()
	case "WAITING_BIND_PASS":
		r.handleBindPass()
	case "WAITING_REBIND_SEC_AUTH":
		r.handleRebindSecAuth()
	case "WAITING_BIND_CREATE_SEC":
		r.handleBindCreateSec()
	case "WAITING_SAFETY_AUTH":
		r.handleSafetyAuth()
	case "WAITING_NEW_PASSWORD":
		r.handleNewPassword()
	case "WAITING_USERNAME_AUTH":
		r.handleUsernameAuth()
	case "WAITING_USERNAME_PASSWORD":
		r.handleUsernamePassword()
	case "WAITING_NEW_USERNAME":
		r.handleNewUsername()
	case "WAITING_DELETE_AUTH":
		r.handleDeleteAuth()
	case "WAITING_UNBIND_AUTH":
		r.handleUnbindAuth()
	case "WAITING_RENEW_CODE":
		r.handleRenewCode()
	case "WAITING_CONFIRM_DELETE":
		r.handleConfirmDelete()
	case "WAITING_GEN_INVITE_COUNT":
		r.handleGenInviteCount()
	case "WAITING_GEN_INVITE_REASON":
		r.handleGenInviteReason()
	case "WAITING_CONFIRM_GEN_INVITE":
		r.handleConfirmGenInvite()
	case "WAITING_GEN_RENEW_DAYS":
		r.handleGenRenewDays()
	case "WAITING_GEN_RENEW_COUNT":
		r.handleGenRenewCount()
	case "WAITING_GEN_RENEW_REASON":
		r.handleGenRenewReason()
	case "WAITING_CONFIRM_GEN_RENEW":
		r.handleConfirmGenRenew()
	case "WAITING_SIMULATE_EXPIRE":
		r.handleSimulateExpire()
	case "WAITING_SIMULATE_EXPIRE_REASON":
		r.handleSimulateExpireReason()
	case "WAITING_CONFIRM_SIMULATE_EXPIRE":
		r.handleConfirmSimulateExpire()
	case "WAITING_CLEAN_WIDOWS_REASON":
		r.handleCleanWidowsReason()
	case "WAITING_CONFIRM_CLEAN_WIDOWS":
		r.handleConfirmCleanWidows()
	case "WAITING_QUERY_USER":
		r.handleQueryUser()
	case "WAITING_SUSPEND_USER":
		r.handleSuspendUser()
	case "WAITING_SUSPEND_REASON":
		r.handleSuspendReason()
	case "WAITING_CONFIRM_SUSPEND_USER":
		r.handleConfirmSuspendUser()
	case "WAITING_FORCE_DELETE_USER":
		r.handleForceDeleteUser()
	case "WAITING_FORCE_DELETE_REASON":
		r.handleForceDeleteReason()
	case "WAITING_CONFIRM_FORCE_DELETE":
		r.handleConfirmForceDelete()
	case "WAITING_QUERY_CODE":
		r.handleQueryCode()
	}
}
