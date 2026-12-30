package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/activity"
	"ccoff-abs-bot/internal/announcements"
	"ccoff-abs-bot/internal/backup"
	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/buildinfo"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/joinverify"
	"ccoff-abs-bot/internal/market"
	"ccoff-abs-bot/internal/metrics"
	"ccoff-abs-bot/internal/operations"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
	"ccoff-abs-bot/internal/titles"
)

var joinVerification *joinverify.Service

type telegramMessageJob struct {
	msg        *tgbotapi.Message
	enqueuedAt time.Time
	turn       *userUpdateTurn
}

type telegramHTTPClient struct {
	longPoll       *http.Client
	callback       *http.Client
	send           *http.Client
	upload         *http.Client
	lastCallback   atomic.Int64
	lastSend       atomic.Int64
	observeMessage func(*tgbotapi.Message) error
}

func newTelegramHTTPClient() *telegramHTTPClient {
	// A membership check and the resulting reply can reuse one connection.
	// The acknowledgement often runs concurrently, so give it its own pool.
	return &telegramHTTPClient{
		longPoll: newTelegramEndpointClient(telegram.TelegramHTTPClientTimeout),
		callback: newTelegramEndpointClient(telegram.TelegramCallbackHTTPTimeout),
		send:     newTelegramEndpointClient(telegram.TelegramSendHTTPTimeout),
		upload:   newTelegramEndpointClient(telegram.TelegramHTTPClientTimeout),
	}
}

func newTelegramEndpointClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Production saw persistent retransmissions on a shared HTTP/2 connection.
	// HTTP/1.1 keeps reuse without multiplexing unrelated requests onto it.
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.ForceAttemptHTTP2 = false
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 5 * time.Second
	transport.IdleConnTimeout = telegram.TelegramIdleConnTimeout
	transport.MaxIdleConns = 16
	transport.MaxIdleConnsPerHost = 8
	return &http.Client{Timeout: timeout, Transport: transport}
}

// Stagger the two pools. The SDK copy validates getMe (including retry_after)
// without changing the live bot or counting probes as user-facing traffic.
func (c *telegramHTTPClient) runInteractiveKeepAlive(bot tgbotapi.BotAPI, ticks <-chan time.Time) {
	var retryAt, lastLog time.Time
	callback := true
	for now := range ticks {
		if now.Before(retryAt) {
			continue
		}
		client, last := c.send, &c.lastSend
		if callback {
			client, last = c.callback, &c.lastCallback
		}
		callback = !callback
		if now.Sub(time.Unix(0, last.Load())) < 20*time.Second {
			continue
		}
		bot.Client = client
		self, err := bot.GetMe()
		if err == nil && self.ID == bot.Self.ID {
			continue
		}
		// Never log the request URL (it contains the bot token).
		code := 0
		delay := time.Minute
		var apiErr *tgbotapi.Error
		if errors.As(err, &apiErr) {
			code = apiErr.Code
			delay = max(delay, time.Duration(apiErr.RetryAfter)*time.Second)
		}
		retryAt = time.Now().Add(delay)
		if lastLog.IsZero() || now.Sub(lastLog) >= 5*time.Minute {
			lastLog = now
			log.Printf("⚠️ Telegram 交互连接保活失败 code=%d retry_in=%s", code, delay)
		}
	}
}

func (c *telegramHTTPClient) Do(req *http.Request) (*http.Response, error) {
	if err := guardTestTelegramRequest(req); err != nil {
		return nil, err
	}
	if c == nil {
		return http.DefaultClient.Do(req)
	}

	endpoint := telegramEndpointFromRequest(req)
	start := time.Now()
	client := c.clientForEndpoint(endpoint)
	var connected atomic.Int64
	var reused atomic.Bool
	if endpoint != "getUpdates" {
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			reused.Store(info.Reused)
			connected.Store(int64(time.Since(start)))
		}}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	}
	resp, err := client.Do(req)
	if err == nil && resp != nil && c.observeMessage != nil && (strings.HasPrefix(endpoint, "send") || endpoint == "forwardMessage") {
		resp.Body = &telegramMessageObservingBody{ReadCloser: resp.Body, observe: c.observeMessage}
	}
	duration := time.Since(start)
	statusCode := 0
	if resp != nil {
		statusCode = resp.StatusCode
		if err == nil && statusCode == http.StatusOK && !resp.Close {
			switch client {
			case c.callback:
				c.lastCallback.Store(time.Now().UnixNano())
			case c.send:
				c.lastSend.Store(time.Now().UnixNano())
			}
		}
	}
	metrics.RecordTelegramAPICall(endpoint, duration, err, statusCode)
	if duration >= telegram.CallbackHandleSlowThreshold && endpoint != "getUpdates" {
		log.Printf("⚠️ Telegram API 调用耗时过长: endpoint=%s duration=%s connection_wait=%s reused=%t err=%s", textfmt.FormatPlainValue(endpoint), duration, time.Duration(connected.Load()), reused.Load(), textfmt.FormatTelegramSendError(err))
	}
	return resp, err
}

func (c *telegramHTTPClient) clientForEndpoint(endpoint string) *http.Client {
	switch endpoint {
	case "getUpdates":
		return c.longPoll
	case "answerCallbackQuery":
		return c.callback
	case "sendDocument", "sendPhoto", "sendVideo", "sendAudio", "sendVoice", "sendAnimation":
		return c.upload
	default:
		return c.send
	}
}

func telegramEndpointFromRequest(req *http.Request) string {
	if req == nil || req.URL == nil {
		return "unknown"
	}
	path := strings.Trim(req.URL.EscapedPath(), "/")
	if path == "" {
		return "unknown"
	}
	parts := strings.Split(path, "/")
	last := parts[len(parts)-1]
	if last == "" {
		return "unknown"
	}
	return last
}

func Run() {
	run(config.LoadConfig)
}

// RunTest is the native, foreground entry point for local source development.
func RunTest() {
	run(func() {
		if err := config.LoadTestConfig(".env.test"); err != nil {
			log.Fatal(err)
		}
	})
}

func run(loadConfig func()) {
	time.Local = time.FixedZone("CST", 8*3600)
	logRuntimeIdentity()

	loadConfig()
	if err := operations.WriteHealth(time.Time{}); err != nil {
		log.Fatal(err)
	}
	if err := prepareTestDirectory(); err != nil {
		log.Fatal(err)
	}
	InitDB()
	if err := books.RecoverBookRequestAnnouncementDeliveriesOnStartup(); err != nil {
		log.Fatalf("book announcement delivery recovery failed; refusing startup: %s", textfmt.FormatPlainError(err))
	}

	abs.DefaultClient = abs.NewAbsClient()
	books.StartBookLibraryEventCollector()

	telegramClient := newTelegramHTTPClient()
	bot, err := tgbotapi.NewBotAPIWithClient(
		config.AppConfig.TgToken,
		tgbotapi.APIEndpoint,
		telegramClient,
	)
	if err != nil {
		log.Panicf("🤖 Bot 启动失败: %s", textfmt.FormatTelegramSendError(err))
	}

	if config.AppConfig.JoinVerifyEnabled {
		admins := make([]int64, 0, len(config.AppConfig.AdminIDs))
		for id := range config.AppConfig.AdminIDs {
			admins = append(admins, id)
		}
		joinVerification = joinverify.New(storage.DB, bot, config.AppConfig.NoticeGroupID, config.AppConfig.JoinVerifyChannelID, bot.Self.ID, config.AppConfig.JoinVerifyChannelURL, admins, bot.Self.UserName)
		telegramClient.observeMessage = func(msg *tgbotapi.Message) error {
			joinVerification.QueueGroupMessage(msg)
			return nil
		}
		if err := joinVerification.Validate(); err != nil {
			log.Fatalf("入群验证配置或权限检查失败: %s", textfmt.FormatTelegramSendError(err))
		}
	}

	if err := announcements.Validate(bot); err != nil {
		log.Fatalf("公告频道权限检查失败: %s", textfmt.FormatTelegramSendError(err))
	}
	if err := announcements.Recover(storage.DB); err != nil {
		log.Fatalf("公告投递恢复失败: %s", textfmt.FormatPlainError(err))
	}
	bot.Debug = false // 建议线上环境关闭上帝视角，避免日志爆炸
	if config.AppConfig.IsTest() {
		if !strings.EqualFold(bot.Self.UserName, config.AppConfig.TestBotUsername) {
			log.Fatal("test Bot identity mismatch: check TEST_BOT_USERNAME and TELEGRAM_BOT_TOKEN")
		}
		log.Printf("🧪 TEST ONLY: bot=@%s version=%s commit=%s ABS=mock", bot.Self.UserName, buildinfo.Version, buildinfo.Commit)
		for id := range config.AppConfig.AdminIDs {
			telegram.SendPlainText(bot, id, "🧪 测试环境 · "+buildinfo.Version+" · "+buildinfo.Commit+"\nABS 使用本地模拟数据。发送 /test 查看测试工具。")
		}
	}
	log.Printf("✅ Bot 已成功启动，当前运行账号: %s", textfmt.FormatPlainValue(bot.Self.UserName))

	if info, err := bot.GetWebhookInfo(); err != nil {
		log.Printf("⚠️ 查询 Telegram webhook 状态失败，将继续尝试清理: %s", textfmt.FormatTelegramSendError(err))
	} else if info.URL != "" || info.PendingUpdateCount > 0 {
		log.Printf("ℹ️ Telegram webhook 状态: url_configured=%t pending_updates=%d", info.URL != "", info.PendingUpdateCount)
	}

	if _, err := bot.Request(tgbotapi.DeleteWebhookConfig{DropPendingUpdates: telegram.TelegramWebhookDropOnStartup && joinVerification == nil}); err != nil {
		log.Fatalf("❌ 清理 Telegram webhook 失败，长轮询无法可靠接收消息: %s", textfmt.FormatTelegramSendError(err))
	}
	log.Printf("✅ Telegram webhook 已清理，开始使用长轮询接收消息: drop_pending=%t", telegram.TelegramWebhookDropOnStartup && joinVerification == nil)
	writeStartupHealth("webhook_cleared", bot.Self.UserName)
	notifyAdminsOnStartup(bot)

	telegram.SweeperOnce.Do(func() {
		telegram.StartMessageSweeper(bot)
	})

	if !config.AppConfig.IsTest() {
		ticker := time.NewTicker(telegram.TelegramKeepAliveInterval / 2)
		defer ticker.Stop()
		go telegramClient.runInteractiveKeepAlive(*bot, ticker.C)
	}
	telegram.StartTelegramDispatcher(bot)
	StartChannelAnnouncementDispatcher(bot)
	if joinVerification != nil {
		go joinVerification.Run(context.Background())
	}

	inbox, err := newMemberInbox(fmt.Sprintf("%s.members-%d", config.AppConfig.DbURL, bot.Self.ID), persistMemberUpdate)
	if err != nil {
		log.Fatalf("成员事件队列不可读: %v", err)
	}
	if !config.AppConfig.IsTest() {
		db, err := storage.DB.DB()
		if err != nil {
			log.Fatal(err)
		}
		if err := backup.RestoreMemberEvents(db, bot.Self.ID, inbox.spool); err != nil {
			log.Fatalf("恢复成员事件失败: %v", err)
		}
	}
	// 正式启动后台核心任务（生命周期巡检与加密备份）
	startBackgroundJobs(bot)

	// 🚨 新增核心：启动全自动榜单定时投递引擎 (包含日榜、周榜、月榜及热门书单)
	game.StartLeaderboardScheduler(bot)
	game.StartSpiritFireScheduler(bot)
	game.StartWorldBossScheduler(bot)
	game.StartActivityEntryScheduler(bot)
	game.StartSectSecretRealmScheduler(bot)
	activity.StartLotteryScheduler(bot)
	game.StartSectLotteryScheduler(bot)
	game.StartSectHornDispatcher(bot)
	StartCompensationDispatcher(bot)
	market.StartMarketplaceExpiryScheduler(bot)
	game.StartGardenMaturityNotifier(bot)
	activity.StartTreasureHuntScheduler(bot)
	activity.StartArenaScheduler(bot)
	activity.StartTribulationScheduler(bot)
	titles.StartScheduler(bot)

	// 🚨 修复隐患 2：实现真正的高并发 Worker 工作池
	jobs := make(chan telegramMessageJob, config.AppConfig.QueueCapacity)
	metrics.RecordMessageQueueState(0, cap(jobs))
	for w := 1; w <= config.AppConfig.WorkerCount; w++ {
		go botWorker(bot, jobs)
	}

	pollTelegramUpdates(bot, jobs, inbox)
}

func pollTelegramUpdates(bot *tgbotapi.BotAPI, jobs chan<- telegramMessageJob, inbox *memberInbox) {
	go inbox.run(bot)
	u := tgbotapi.NewUpdate(0)
	u.Timeout = telegram.TelegramLongPollTimeout
	u.AllowedUpdates = []string{"message", "callback_query", "chat_member"}

	log.Printf("✅ Telegram 长轮询已启动: timeout=%ds allowed_updates=%s", telegram.TelegramLongPollTimeout, textfmt.FormatPlainValue(strings.Join(u.AllowedUpdates, ",")))
	writeStartupHealth("polling_started", bot.Self.UserName)

	for {
		updates, err := bot.GetUpdates(u)
		if err != nil {
			var apiErr *tgbotapi.Error
			if errors.As(err, &apiErr) && apiErr.Code == telegram.TelegramPollConflictError {
				log.Fatalf("❌ Telegram getUpdates 冲突：同一个 Bot Token 正被其他进程或部署实例接收更新，请先停止旧实例。err=%s", textfmt.FormatTelegramSendError(err))
			}

			log.Printf("⚠️ Telegram getUpdates 失败，%s 后重试: %s", telegram.TelegramPollRetryDelay, textfmt.FormatTelegramSendError(err))
			time.Sleep(telegram.TelegramPollRetryDelay)
			continue
		}

		if err := operations.WriteHealth(time.Now()); err != nil {
			log.Printf("write runtime health failed: %v", err)
		}
		if len(updates) == 0 {
			continue
		}

		firstID := updates[0].UpdateID
		lastID := updates[len(updates)-1].UpdateID
		metrics.RecordMessageQueueState(len(jobs), cap(jobs))
		log.Printf("📥 收到 Telegram updates: count=%d first=%d last=%d queue=%d/%d", len(updates), firstID, lastID, len(jobs), cap(jobs))

		for _, update := range updates {
			dispatchWithMemberSink(bot, jobs, update, inbox.accept)
			if update.UpdateID >= u.Offset {
				u.Offset = update.UpdateID + 1
			}
		}
	}
}

func dispatchTelegramUpdate(bot *tgbotapi.BotAPI, jobs chan<- telegramMessageJob, update tgbotapi.Update) {
	// Direct dispatch is used without a long-poll inbox by local callers.
	dispatchWithMemberSink(bot, jobs, update, persistMemberUpdate)
}

func dispatchWithMemberSink(bot *tgbotapi.BotAPI, jobs chan<- telegramMessageJob, update tgbotapi.Update, saveMember func(tgbotapi.Update) error) {
	if !testUpdateAllowed(update) {
		return
	}
	if update.ChatMember != nil {
		if joinVerification != nil {
			joinVerification.InvalidateMemberUpdate(update.ChatMember)
		}
		// Never advance the poll offset if neither durable destination is writable.
		var lastAlert time.Time
		for {
			if err := saveMember(update); err == nil {
				return
			} else {
				log.Printf("无法暂存成员事件: %v", err)
			}
			if bot != nil && time.Since(lastAlert) >= time.Hour {
				lastAlert = time.Now()
				telegram.NotifySuperAdminsPlain(bot, "成员事件无法写入数据库或本地暂存目录，已暂停确认更新并自动重试。请检查数据卷空间和写入权限。")
			}
			time.Sleep(telegram.TelegramPollRetryDelay)
		}
	}
	if update.Message != nil {
		if joinVerification != nil {
			joinVerification.QueueGroupMessage(update.Message)
		}
		if handleGroupServiceMessage(bot, update.Message) {
			return
		}
		if !isInteractiveUserMessage(update.Message) {
			return
		}
		logIncomingMessage(update.Message)
		turn := reserveUserMessage(update.Message.From.ID, cap(jobs))
		if turn == nil {
			metrics.RecordMessageQueueDropped()
			// Never perform a network send from the polling loop.
			telegram.EnqueueTelegramAsync(telegram.TelegramAsyncJob{Kind: "message_queue_busy", DedupeKey: fmt.Sprintf("message_queue_busy:%d", update.Message.From.ID), Send: func() error {
				return telegram.ReplyTextChecked(bot, update.Message.Chat.ID, "⚠️ 当前系统繁忙，请稍后再试。")
			}})
			return
		}
		job := telegramMessageJob{msg: update.Message, enqueuedAt: time.Now(), turn: turn}
		turn.whenReady(func() {
			select {
			case jobs <- job:
				metrics.RecordMessageQueueState(len(jobs), cap(jobs))
			default:
				turn.finish()
				metrics.RecordMessageQueueDropped()
			}
		})
	}

	if update.CallbackQuery != nil && update.CallbackQuery.From != nil {
		enqueueCallback(bot, update.CallbackQuery, update.UpdateID)
	}
}

func handleQueuedCallback(bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, turn *userUpdateTurn, queuedAt time.Time, updateID int) {
	defer turn.finish()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("⚠️ 处理 callback 时发生 panic，已恢复: user=%d data=%s panic=%s\nstack:\n%s",
				cb.From.ID, textfmt.FormatPlainValue(cb.Data), textfmt.FormatPlainValue(r), string(debug.Stack()))
		}
	}()
	var queueWait, lockWait, membership time.Duration
	defer func() { logCallbackHandlingDuration(cb, queuedAt, queueWait, lockWait, membership) }()
	queueWait = time.Since(queuedAt)
	metrics.RecordQueueWait(queueWait)
	lockStart := time.Now()
	unlock := telegram.LockUser(cb.From.ID)
	lockWait = time.Since(lockStart)
	defer unlock()
	// Every private feature can replace the active wizard, including
	// callbacks handled before the ordinary menus below.
	opensBookRequestPrice := cb.Data == bookRequestPriceMenuCallback
	if !opensBookRequestPrice && cb.Message != nil && cb.Message.Chat != nil && cb.Message.Chat.IsPrivate() && cb.Message.Chat.ID == cb.From.ID && !strings.HasPrefix(cb.Data, groupAdminPrefix) {
		clearGroupAdminSession(cb.From.ID)
	}
	if strings.HasPrefix(cb.Data, joinverify.CallbackPrefix) {
		if joinVerification == nil {
			telegram.AnswerCallback(bot, cb.ID, "入群验证当前未启用。")
		} else {
			telegram.AnswerCallback(bot, cb.ID, joinVerification.CallbackWithUpdateID(cb, updateID))
		}
		return
	}
	if joinVerification != nil {
		start := time.Now()
		ok, hint := joinVerification.Check(cb.From.ID)
		membership = time.Since(start)
		if !ok {
			telegram.AnswerCallback(bot, cb.ID, hint)
			if cb.Message != nil && cb.Message.Chat != nil {
				sendJoinVerificationAccessMessage(bot, cb.Message.Chat.ID, cb.From.ID, hint)
			}
			return
		}
	} else if config.AppConfig != nil && config.AppConfig.NoticeGroupID != 0 {
		start := time.Now()
		allowed := telegram.IsUserInGroupFresh(bot, cb.From.ID, config.AppConfig.NoticeGroupID)
		membership = time.Since(start)
		if !allowed {
			telegram.AnswerCallbackAlert(bot, cb.ID, "⚠️ 访问受限：请先加入官方交流群再使用本功能。")
			return
		}
	}
	if opensBookRequestPrice {
		handleAdminMenuCallback(bot, cb)
		return
	}
	isOwnPrivateChat := cb.Message != nil && cb.Message.Chat != nil && cb.Message.Chat.IsPrivate() && cb.Message.Chat.ID == cb.From.ID
	if isOwnPrivateChat && !strings.HasPrefix(cb.Data, "garden:") {
		game.LeaveGardenSellFlow(cb.From.ID)
		game.LeaveGardenOpenFlow(cb.From.ID)
	}
	if market.HandleSpiritFireListingCallback(bot, cb) {
		if isOwnPrivateChat {
			game.LeaveSpiritFireLoadout(cb.From.ID)
		}
		return
	}
	if isOwnPrivateChat {
		market.LeaveSpiritFireListing(cb.From.ID)
		if !strings.HasPrefix(cb.Data, "sf:draft:") {
			game.LeaveSpiritFireLoadout(cb.From.ID)
		}
	}
	if game.HandleFireRankCallback(bot, cb) || game.HandleSpiritFireCallback(bot, cb) {
		return
	}
	if activity.HandleLotteryEntryCallback(bot, cb) {
		return
	}
	if game.HandleBreakthroughGuardCallback(bot, cb) {
		return
	}
	if activity.HandleTreasureHuntCallback(bot, cb) {
		return
	}
	if activity.HandleArenaCallback(bot, cb) {
		return
	}
	if activity.HandleTribulationCallback(bot, cb) || titles.HandleCallback(bot, cb) {
		return
	}
	if game.HandleGardenCallback(bot, cb) {
		return
	}
	if game.HandleSectMemberPageCallback(bot, cb) {
		return
	}
	if account.HandleWealthLeaderboardCallback(bot, cb) {
		return
	}
	if handleMenuCallback(bot, cb) {
		return
	}
	if handleGroupReplyCallback(bot, cb) {
		return
	}
	if handleGroupAdminCallback(bot, cb) {
		return
	}
	if handleAdminMenuCallback(bot, cb) {
		return
	}
	books.HandleBookRequestCallback(bot, cb)
}

func sendJoinVerificationAccessMessage(bot *tgbotapi.BotAPI, chatID, userID int64, hint string) {
	msg := joinVerification.AccessMessage(chatID, userID, hint)
	if _, err := telegram.SendAutoDelete(bot, msg); err != nil {
		log.Printf("发送验证入口失败: user=%d err=%s", userID, textfmt.FormatTelegramSendError(err))
	}
}

func handlePrivateStartFastPath(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	if msg == nil || msg.Chat == nil || msg.From == nil || !msg.Chat.IsPrivate() {
		return false
	}
	if !telegram.IsTelegramCommandText(msg.Text, "/start") {
		return false
	}
	if joinverify.IsStart(msg.Text) {
		return false
	}
	if activity.IsLotteryStart(msg.Text) {
		return false
	}
	if _, ok := account.ParseReferralStartPayload(msg.Text); ok {
		return false
	}

	userID := msg.From.ID
	chatID := msg.Chat.ID

	// 快速路径必须与 worker 持有同一把用户锁后才能清理会话：
	// 否则 worker 正在处理的上一条消息可能在 clearSession 后把旧会话重新写回（会话复活），
	// 下一条用户消息会被复活的中途步骤拦截。
	// 锁被占用说明该用户有消息在途——此时回退到正常队列，由 worker 持锁按序处理 /start。
	unlock, locked := telegram.TryLockUser(userID)
	if !locked {
		return false
	}
	defer unlock()

	telegram.ClearSession(userID)
	log.Printf("⚡ 私聊 /start 快速响应: user=%d chat=%d message_id=%d", userID, chatID, msg.MessageID)

	if err := telegram.SendUserMainMenu(bot, chatID, "👋 欢迎使用【昔风听书助手】："); err != nil {
		msg := tgbotapi.NewMessage(chatID, "欢迎使用【昔风听书助手】。主菜单暂时发送失败，请稍后再试或联系管理员查看 Bot 日志。")
		if _, fallbackErr := telegram.SendNoAutoDelete(bot, msg); fallbackErr != nil {
			log.Printf("发送 /start 纯文本兜底失败: chat=%d err=%s", chatID, textfmt.FormatTelegramSendError(fallbackErr))
		}
	}

	return true
}

func notifyAdminsOnStartup(bot *tgbotapi.BotAPI) {
	if config.AppConfig == nil || !config.AppConfig.StartupNotifyAdmins {
		return
	}

	text := "【昔风听书助手启动自检】\n" +
		"进程已完成 Telegram 登录和 webhook 清理，即将进入长轮询。\n" +
		"如果你能收到这条消息，说明当前运行实例的 Token 和 Telegram 发送链路可用。"

	for adminID := range config.AppConfig.AdminIDs {
		msg := tgbotapi.NewMessage(adminID, text)
		if _, err := telegram.SendNoAutoDelete(bot, msg); err != nil {
			log.Printf("发送启动自检通知失败: admin=%d err=%s", adminID, textfmt.FormatTelegramSendError(err))
			continue
		}
		log.Printf("✅ 已发送启动自检通知: admin=%d", adminID)
	}
}

func writeStartupHealth(stage string, botUsername string) {
	if config.AppConfig == nil {
		return
	}
	dir := storage.SqliteDatabaseDir(config.AppConfig.DbURL)
	if dir == "" {
		return
	}
	content := "stage=" + stage + "\n" +
		"bot=" + textfmt.FormatPlainValue(botUsername) + "\n" +
		"at=" + time.Now().Format(time.RFC3339) + "\n"

	path := filepath.Join(dir, "bot_startup_health.txt")
	if err := os.WriteFile(path, []byte(content), 0640); err != nil {
		log.Printf("⚠️ 写入启动健康标记失败: path=%s err=%s", textfmt.FormatPlainValue(path), textfmt.FormatPlainError(err))
	}
}

func logRuntimeIdentity() {
	exePath, exeErr := os.Executable()
	cwd, cwdErr := os.Getwd()

	exeModTime := ""
	if exeErr == nil {
		if stat, err := os.Stat(exePath); err == nil {
			exeModTime = stat.ModTime().Format(time.RFC3339)
		}
	}

	if exeErr != nil {
		exePath = "unknown: " + textfmt.FormatPlainError(exeErr)
	}
	if cwdErr != nil {
		cwd = "unknown: " + textfmt.FormatPlainError(cwdErr)
	}

	log.Printf("ℹ️ 运行身份: exe=%s exe_mtime=%s cwd=%s", textfmt.FormatPlainValue(exePath), textfmt.FormatPlainValue(exeModTime), textfmt.FormatPlainValue(cwd))
}

func logIncomingMessage(msg *tgbotapi.Message) {
	if msg == nil || msg.Chat == nil {
		return
	}

	fromID := int64(0)
	if msg.From != nil {
		fromID = msg.From.ID
	}

	text := ""
	if fields := strings.Fields(msg.Text); len(fields) > 0 && strings.HasPrefix(fields[0], "/") {
		text = strings.ToLower(fields[0])
	}

	if text != "" {
		log.Printf("📨 Telegram 命令入队: command=%s user=%d chat=%d message_id=%d", textfmt.FormatPlainValue(text), fromID, msg.Chat.ID, msg.MessageID)
	}
}

func logMessageHandlingDuration(msg *tgbotapi.Message, startedAt time.Time) {
	if msg == nil || msg.Chat == nil || startedAt.IsZero() {
		return
	}
	duration := time.Since(startedAt)
	if duration <= telegram.MessageHandleSlowThreshold {
		return
	}
	metrics.RecordSlowMessageHandle()
	fromID := int64(0)
	if msg.From != nil {
		fromID = msg.From.ID
	}
	command := ""
	if fields := strings.Fields(msg.Text); len(fields) > 0 && strings.HasPrefix(fields[0], "/") {
		command = strings.ToLower(fields[0])
	}
	log.Printf("⚠️ Telegram 消息处理耗时过长: user=%d chat=%d message_id=%d command=%s duration=%s", fromID, msg.Chat.ID, msg.MessageID, textfmt.FormatPlainValue(command), duration)
}

func logCallbackHandlingDuration(cb *tgbotapi.CallbackQuery, startedAt time.Time, queueWait, lockWait, membership time.Duration) {
	if cb == nil || cb.From == nil || startedAt.IsZero() {
		return
	}
	duration := time.Since(startedAt)
	if duration <= telegram.CallbackHandleSlowThreshold {
		return
	}
	metrics.RecordSlowCallbackHandle()
	chatID := int64(0)
	messageID := 0
	if cb.Message != nil && cb.Message.Chat != nil {
		chatID = cb.Message.Chat.ID
		messageID = cb.Message.MessageID
	}
	log.Printf("⚠️ Telegram callback 处理耗时过长: user=%d chat=%d message_id=%d data=%s duration=%s queue=%s lock=%s membership=%s", cb.From.ID, chatID, messageID, textfmt.FormatPlainValue(cb.Data), duration, queueWait, lockWait, membership)
}

// 高并发消费者
func botWorker(bot *tgbotapi.BotAPI, jobs <-chan telegramMessageJob) {
	for job := range jobs {
		func() {
			defer job.turn.finish()
			startedAt := time.Now()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("⚠️ botWorker 处理消息时发生 panic，已恢复: panic=%s\nstack:\n%s", textfmt.FormatPlainValue(r), string(debug.Stack()))
				}
			}()

			if !job.enqueuedAt.IsZero() {
				metrics.RecordQueueWait(time.Since(job.enqueuedAt))
			}
			msg := job.msg
			if msg == nil {
				return
			}
			if queueWait := time.Since(job.enqueuedAt); !job.enqueuedAt.IsZero() && queueWait > telegram.MessageQueueSlowWaitThreshold {
				fromID := int64(0)
				if msg.From != nil {
					fromID = msg.From.ID
				}
				log.Printf("⚠️ Telegram 消息队列等待过久: user=%d chat=%d message_id=%d wait=%s queue=%d/%d", fromID, msg.Chat.ID, msg.MessageID, queueWait, len(jobs), cap(jobs))
			}
			metrics.RecordMessageQueueState(len(jobs), cap(jobs))
			defer logMessageHandlingDuration(msg, startedAt)

			// 没有 From 的消息直接忽略，避免 handleInteractiveMessage 空指针 panic
			if msg.From == nil {
				log.Printf("⚠️ 忽略无 From 的消息: chat=%d message_id=%d", msg.Chat.ID, msg.MessageID)
				return
			}
			// The dispatcher queues only ready turns. /start network work runs
			// here, never on the long-poll receive loop.
			if handlePrivateStartFastPath(bot, msg) {
				return
			}
			lockWaitStart := time.Now()
			unlock := telegram.LockUser(msg.From.ID)
			if wait := time.Since(lockWaitStart); wait > telegram.UserLockSlowWaitThreshold {
				metrics.RecordSlowUserLockWait()
				log.Printf("⚠️ 用户锁等待过久: user=%d chat=%d message_id=%d wait=%s", msg.From.ID, msg.Chat.ID, msg.MessageID, wait)
			}
			defer unlock()
			if telegram.IsTelegramCommandText(msg.Text, "/start") {
				log.Printf("ℹ️ worker 处理 /start: user=%d chat=%d message_id=%d", msg.From.ID, msg.Chat.ID, msg.MessageID)
			}
			if handleTestCommand(bot, msg) {
				return
			}
			handleInteractiveMessage(bot, msg)
			if msg.Chat != nil && msg.Chat.ID < 0 {
				if err := titles.TrackMember(msg.Chat.ID, msg.Chat.Title, msg.From.ID); err != nil {
					log.Printf("⚠️ 更新群成员默认称号失败: %s", textfmt.FormatPlainError(err))
				}
			}
		}()
	}
}
