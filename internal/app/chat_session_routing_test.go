package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/books"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/game"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
)

func setupMarketplaceCardLookupTest(t *testing.T) {
	t.Helper()
	if err := storage.DB.AutoMigrate(&model.InviteCode{}, &model.RenewCode{}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range storage.DatabaseIndexes {
		if strings.Contains(statement, "_marketplace_card_prefix") {
			if err := storage.DB.Exec(statement).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	config.AppConfig.SecurityPepper = strings.Repeat("s", 64)
}

func TestPrivateWizardsLeaveGroupMessagesToGroupHandlers(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	setupMarketplaceCardLookupTest(t)
	if err := storage.DB.AutoMigrate(&model.MarketplaceListing{}, &model.MarketplaceSecret{}, &model.LotteryActivity{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.GroupReply{Keyword: "图书馆几点开门", Content: "图书馆早上九点开门", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	msg := &tgbotapi.Message{MessageID: 42, From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: config.AppConfig.NoticeGroupID, Type: "supergroup"}}
	for _, tc := range []struct {
		step, groupCommand, commandReply string
	}{
		{"WAITING_MARKET_SECRETS", "交易行", "暂时没有在售商品"},
		{"WAITING_LOTTERY_MODE", "抽奖列表", "当前没有可参与"},
		{"WAITING_SECT_LOTTERY_TITLE", "创建宗门抽奖", "请私聊"},
		{"WAITING_CONFIRM_CULTIVATION_ADMIN_WRITE", "重载斗气配置", "请私聊"},
		{"WAITING_CONFIRM_SECT_REALM_CONFIG", "设置秘境倍率 normal 1 100 100", "请私聊"},
		{"WAITING_OPEN_REG_VALUE", "开放注册", "私聊"},
		{"WAITING_COMPENSATION_POINTS", "用户补偿", "私聊"},
		{codeCashoutAdminConfirmStep, "卡密回收状态", "请在私聊"},
		{"CHANNEL_ANN_RECOVERY", "频道公告异常", "私聊"},
		{"WAITING_CONFIRM_BOOK_ANNOUNCEMENT_SENT", "公告异常", "私聊"},
		{groupAdminInputStep, "", ""},
		{bookRequestPriceInputStep, "求书价格", "私聊"},
		{"WAITING_CONFIRM_BREAKTHROUGH", "", ""},
	} {
		t.Run(tc.step, func(t *testing.T) {
			telegram.ClearSession(1)
			session := telegram.GetSession(1)
			session.SetStep(tc.step)
			session.SetTemp("draft", "private")
			assertGroupReply := func(text, want string) {
				t.Helper()
				before := len(*requests)
				msg.Text = text
				handleInteractiveMessage(bot, msg)
				if len(*requests) != before+1 || !strings.Contains((*requests)[before].fields["text"], want) {
					t.Fatalf("group input %q did not receive %q: %+v", text, want, (*requests)[before:])
				}
				if telegram.GetSession(1) != session || session.GetStep() != tc.step || session.GetTemp("draft") != "private" {
					t.Fatalf("group input %q changed private draft", text)
				}
			}
			assertGroupReply("图书馆几点开门", "图书馆早上九点开门")
			if tc.groupCommand != "" {
				assertGroupReply(tc.groupCommand, tc.commandReply)
			}
		})
	}
}

func TestGroupMarketplaceCardPasteIsQueuedForDeletion(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	setupMarketplaceCardLookupTest(t)
	const numericReference = "1234567890123456"
	const referenceReply = "工单查询说明"
	if err := storage.DB.Create(&model.GroupReply{Keyword: numericReference, Content: referenceReply, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	const formattedCode = "OLD Invite/Example"
	const punctuatedCode = "OLD/Invite:Example"
	for _, code := range []string{"abcdef0123456789", "YQM-abcdef012345", "1234567890123457", "OLD-Invite-Example", formattedCode, punctuatedCode, "旧卡 A2", "A 7"} {
		if err := storage.CreateInviteCodeRecord(storage.DB, code); err != nil {
			t.Fatal(err)
		}
	}
	if err := storage.CreateRenewCodeRecord(storage.DB, "R7-ABCDEF0123456789", 7); err != nil {
		t.Fatal(err)
	}

	session := telegram.GetSession(1)
	session.SetTemp("market_name", "续期卡")
	msg := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: config.AppConfig.NoticeGroupID, Type: "supergroup"}}
	for i, tc := range []struct {
		step       string
		text       string
		wantDelete int64
		wantReply  string
	}{
		{"WAITING_MARKET_SECRETS", "abcdef0123456789", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "VIPabcdef0123456789", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "abcabcdef0123456789def", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "OLD-Invite-Example", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码 OLD-Invite-Example 请查收", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码：OLD-Invite-Example", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码:【OLD-Invite-Example】，请查收。", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码：_OLD-Invite-Example_", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码：【" + punctuatedCode + "】，请查收。", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码:" + punctuatedCode + " 请查收", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码：OLD-Invite-Unknown", 0, ""},
		{"WAITING_MARKET_SECRETS", "邀请码：" + formattedCode, 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "🎫 邀请码:  " + formattedCode, 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码：【" + formattedCode + "】，请查收。", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "邀请码 " + formattedCode, 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "Please use " + formattedCode + " today", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "请使用（旧卡 A2）领取", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "请使用 A 7 领取", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "请用" + formattedCode + "领取", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "Please use OLD Invite/Unknown today", 0, ""},
		{"WAITING_MARKET_SECRETS", "Please use OLD Other/Example today", 0, ""},
		{"WAITING_MARKET_SECRETS", "邀请码：OLD Invite/Unknown", 0, ""},
		{"WAITING_MARKET_SECRETS", "_abcdef0123456789_", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "续期卡__R7-ABCDEF0123456789__", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "🎫 邀请码：abcdef0123456789", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "YQM-abcdef012345", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "VIPYQM-abcdef012345END", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "逐行粘贴\r\n  R7-ABCDEF0123456789  \r\n另一个条目", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_PRICE", "R7-ABCDEF0123456789", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", "1234567890123457", 1, "请回到私聊发送卡密。"},
		{"WAITING_MARKET_SECRETS", numericReference, 0, referenceReply},
		{"WAITING_MARKET_SECRETS", "_" + numericReference + "_", 0, ""},
		{"WAITING_MARKET_PRICE", "普通群消息", 0, ""},
	} {
		session.SetStep(tc.step)
		msg.MessageID = 400 + i
		msg.Text = tc.text
		before := len(*requests)
		handleInteractiveMessage(bot, msg)

		var count int64
		if err := storage.DB.Model(&model.AutoDeleteMsg{}).Where("chat_id = ? AND message_id = ?", msg.Chat.ID, msg.MessageID).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != tc.wantDelete {
			t.Fatalf("message %d: queued %d deletions, want %d", msg.MessageID, count, tc.wantDelete)
		}
		if tc.wantReply == "" {
			if len(*requests) != before {
				t.Fatalf("message %d: received an unexpected reply", msg.MessageID)
			}
		} else if len(*requests) != before+1 || (*requests)[before].fields["text"] != tc.wantReply {
			t.Fatalf("message %d: expected reply %q", msg.MessageID, tc.wantReply)
		}
		if telegram.GetSession(1) != session || session.GetStep() != tc.step || session.GetTemp("market_name") != "续期卡" {
			t.Fatal("group message changed the private marketplace draft")
		}
	}
	msg.MessageID++
	msg.Text = ""
	msg.Caption = "邀请码：_OLD-Invite-Example_"
	handleInteractiveMessage(bot, msg)
	if err := storage.DB.Where("chat_id = ? AND message_id = ? AND delete_at <= ?", msg.Chat.ID, msg.MessageID, time.Now()).First(&model.AutoDeleteMsg{}).Error; err != nil {
		t.Fatalf("card in group caption was not queued for deletion: %v", err)
	}
	msg.MessageID++
	msg.Caption = "🎫 卡密：" + formattedCode + " 请查收"
	msg.CaptionEntities = []tgbotapi.MessageEntity{{Type: "code", Offset: 6, Length: len(formattedCode)}}
	handleInteractiveMessage(bot, msg)
	if err := storage.DB.Where("chat_id = ? AND message_id = ? AND delete_at <= ?", msg.Chat.ID, msg.MessageID, time.Now()).First(&model.AutoDeleteMsg{}).Error; err != nil {
		t.Fatalf("formatted group caption card was not queued for deletion: %v", err)
	}
}

func TestLongGroupMessageKeepsMarketplaceCardLookupBounded(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	setupMarketplaceCardLookupTest(t)
	if err := storage.CreateInviteCodeRecord(storage.DB, "legacy book pass"); err != nil {
		t.Fatal(err)
	}
	if err := storage.CreateRenewCodeRecord(storage.DB, "R30-abcdef0123456789", 30); err != nil {
		t.Fatal(err)
	}
	telegram.GetSession(1).SetStep("WAITING_MARKET_SECRETS")
	var catalog strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&catalog, "%d. 《书目第 %d 册》 (PDF) / 作者 %d、", i, i, i)
	}
	msg := &tgbotapi.Message{MessageID: 500, From: &tgbotapi.User{ID: 1},
		Chat: &tgbotapi.Chat{ID: config.AppConfig.NoticeGroupID, Type: "supergroup"}, Text: catalog.String()}
	var queries int
	count := func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if strings.Contains(sql, "invite_codes") || strings.Contains(sql, "renew_codes") {
			queries++
		}
	}
	if err := storage.DB.Callback().Query().After("gorm:query").Register("test:count_card_queries", count); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Callback().Row().After("gorm:row").Register("test:count_card_queries", count); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Callback().Raw().After("gorm:raw").Register("test:count_card_queries", count); err != nil {
		t.Fatal(err)
	}
	before := len(*requests)
	start := time.Now()
	handleInteractiveMessage(bot, msg)
	t.Logf("catalog lookup issued %d card queries in %s", queries, time.Since(start))
	if queries == 0 || queries > 2 {
		t.Fatalf("expected one or two card queries, got %d", queries)
	}
	if len(*requests) != before || treasureTestCount(t, &model.AutoDeleteMsg{}) != 0 {
		t.Fatal("the card detector intercepted a card-free catalog")
	}
	msg.MessageID++
	msg.Text += " 请使用 legacy book pass 领取"
	queries = 0
	handleInteractiveMessage(bot, msg)
	if queries == 0 || queries > 2 {
		t.Fatalf("catalog with a card issued %d card queries", queries)
	}
	if err := storage.DB.Where("chat_id = ? AND message_id = ? AND delete_at <= ?", msg.Chat.ID, msg.MessageID, time.Now()).First(&model.AutoDeleteMsg{}).Error; err != nil {
		t.Fatalf("a card at the end of a long message was not queued for deletion: %v", err)
	}
	const unmaskedCode = "archived code with spaces"
	if err := storage.DB.Create(&model.InviteCode{CodeHash: security.HashSensitiveToken(unmaskedCode)}).Error; err != nil {
		t.Fatal(err)
	}
	msg.MessageID++
	msg.Text = catalog.String() + " 请使用 " + unmaskedCode + " 领取"
	queries = 0
	start = time.Now()
	handleInteractiveMessage(bot, msg)
	t.Logf("catalog with a hash-only card issued %d card queries in %s", queries, time.Since(start))
	if queries == 0 || queries > 2 {
		t.Fatalf("catalog with a hash-only card issued %d card queries", queries)
	}
	if err := storage.DB.Where("chat_id = ? AND message_id = ? AND delete_at <= ?", msg.Chat.ID, msg.MessageID, time.Now()).First(&model.AutoDeleteMsg{}).Error; err != nil {
		t.Fatalf("a hash-only card at the end of a long message was not queued for deletion: %v", err)
	}
}

func TestReservedInvitePasteIsQueuedBeforeRegistrationOutcome(t *testing.T) {
	for _, raw := range []string{"书票", "OLD Invite Registration Pass"} {
		t.Run(raw, func(t *testing.T) {
			bot, _ := groupReplyFixture(t)
			setupMarketplaceCardLookupTest(t)
			if err := storage.CreateInviteCodeRecord(storage.DB, raw); err != nil {
				t.Fatal(err)
			}
			hash := security.HashSensitiveToken(raw)
			telegram.GetSession(1).SetStep("WAITING_MARKET_SECRETS")
			session := telegram.GetSession(2)
			session.SetStep("WAITING_REG_PASS")
			session.SetTemp("username", "new-reader")
			session.SetTemp("invite_hash", hash)
			session.SetTemp("security_code_hash", security.HashSensitiveToken("test security code"))
			group := &tgbotapi.Message{From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: config.AppConfig.NoticeGroupID, Type: "supergroup"}, MessageID: 700, Text: raw}
			register := &tgbotapi.Message{From: &tgbotapi.User{ID: 2}, Chat: &tgbotapi.Chat{ID: 2, Type: "private"}, Text: "test-password"}
			loadInvite := func() model.InviteCode {
				t.Helper()
				var invite model.InviteCode
				if err := storage.DB.Where("code_hash = ?", hash).First(&invite).Error; err != nil {
					t.Fatal(err)
				}
				return invite
			}
			deletionQueued := func() bool {
				t.Helper()
				var count int64
				if err := storage.DB.Model(&model.AutoDeleteMsg{}).Where("chat_id = ? AND message_id = ? AND delete_at <= ?", group.Chat.ID, group.MessageID, time.Now()).Count(&count).Error; err != nil {
					t.Fatal(err)
				}
				return count != 0
			}
			previousClient := abs.DefaultClient
			t.Cleanup(func() { abs.DefaultClient = previousClient })
			config.AppConfig.AbsTemplateID = "registration-template"
			attempts := 0
			abs.DefaultClient = &abs.AbsClient{BaseURL: "https://abs.invalid", Token: "test", HttpClient: &http.Client{Transport: messageObserverTransport(func(req *http.Request) (*http.Response, error) {
				response := httptest.NewRecorder()
				switch {
				case req.Method == http.MethodGet && req.URL.Path == "/api/users/registration-template":
					fmt.Fprint(response, `{"permissions":{},"librariesAccessible":[]}`)
				case req.Method == http.MethodPost && req.URL.Path == "/api/users":
					attempts++
					if invite := loadInvite(); !invite.IsUsed || invite.UsedByID != 2 || !invite.RegistrationReserved {
						t.Fatal("invite was not reserved when ABS registration began")
					}
					group.MessageID++
					handleInteractiveMessage(bot, group)
					if !deletionQueued() {
						t.Errorf("reserved invite paste was not queued during registration attempt %d", attempts)
					}
					if attempts == 1 {
						response.WriteHeader(http.StatusServiceUnavailable)
					} else {
						response.WriteHeader(http.StatusCreated)
						fmt.Fprint(response, `{"user":{"id":"registered-reader"}}`)
					}
				default:
					t.Fatalf("unexpected ABS request %s %s", req.Method, req.URL.Path)
				}
				return response.Result(), nil
			})}}
			handleInteractiveMessage(bot, register)
			if invite := loadInvite(); attempts != 1 || invite.IsUsed || invite.UsedByID != 0 || invite.RegistrationReserved {
				t.Fatal("failed ABS registration did not return the invite")
			}
			handleInteractiveMessage(bot, register)
			if invite := loadInvite(); attempts != 2 || !invite.IsUsed || invite.UsedByID != 2 || invite.RegistrationReserved {
				t.Fatal("successful registration did not consume the invite")
			}
			var user model.User
			if err := storage.DB.Where("telegram_id = ?", 2).First(&user).Error; err != nil || user.AbsUserID != "registered-reader" {
				t.Fatalf("successful registration did not persist the user: %v", err)
			}
			group.MessageID++
			handleInteractiveMessage(bot, group)
			if deletionQueued() {
				t.Fatal("a consumed invite was still included in group card detection")
			}
		})
	}
}

func TestLegacyInviteReservationMigrationUsesLastRegistrationOutcome(t *testing.T) {
	groupReplyFixture(t)
	setupMarketplaceCardLookupTest(t)
	cases := []struct {
		actions []string
		used    bool
		want    bool
	}{
		{[]string{"RESERVE_INVITE_CODE"}, true, true},
		{[]string{"RESERVE_INVITE_CODE", "USE_INVITE_CODE"}, true, false},
		{[]string{"RESERVE_INVITE_CODE", "RELEASE_INVITE_CODE"}, false, false},
		{[]string{"RESERVE_INVITE_CODE", "RELEASE_INVITE_CODE", "RESERVE_INVITE_CODE"}, true, true},
		{nil, true, false},
	}
	for i, tc := range cases {
		invite := model.InviteCode{CodeHash: fmt.Sprintf("legacy-%d", i), IsUsed: tc.used}
		if err := storage.DB.Create(&invite).Error; err != nil {
			t.Fatal(err)
		}
		for _, action := range tc.actions {
			if err := storage.WriteAuditLogInTx(storage.DB, 2, action, fmt.Sprintf("invite_code_id=%d", invite.ID), 0, "legacy registration"); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 2 {
		if err := storage.MigrateLegacyInviteRegistrationReservations(storage.DB); err != nil {
			t.Fatal(err)
		}
	}
	var invites []model.InviteCode
	if err := storage.DB.Order("id").Find(&invites).Error; err != nil {
		t.Fatal(err)
	}
	if len(invites) != len(cases) {
		t.Fatalf("migration returned %d invites, want %d", len(invites), len(cases))
	}
	for i, tc := range cases {
		if invites[i].RegistrationReserved != tc.want {
			t.Fatalf("legacy invite %d reserved = %v, want %v", i, invites[i].RegistrationReserved, tc.want)
		}
	}
}

func TestMarketplaceCardLookupUsesIndexesWithLargeHistory(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	if err := storage.DB.AutoMigrate(&model.InviteCode{}, &model.RenewCode{}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"invite_codes", "renew_codes"} {
		if err := storage.DB.Exec(fmt.Sprintf(`WITH RECURSIVE history(n) AS (
			SELECT 1 UNION ALL SELECT n + 1 FROM history WHERE n < 75000
		)
		INSERT INTO %s (code_hash, code_preview, is_used)
		SELECT printf('historical-%%d', n), printf('%%04x****%%04x', n %% 65536, n %% 65536), n %% 2 FROM history`, table)).Error; err != nil {
			t.Fatal(err)
		}
	}
	setupMarketplaceCardLookupTest(t)
	const liveCode = "请用旧卡密领取书目"
	const usedCode = "OLD Used Book Pass"
	const shortCode = "书票"
	if err := storage.CreateInviteCodeRecord(storage.DB, liveCode); err != nil {
		t.Fatal(err)
	}
	if err := storage.CreateRenewCodeRecord(storage.DB, usedCode, 30); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.InviteCode{CodeHash: security.HashSensitiveToken(shortCode)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Model(&model.RenewCode{}).Where("code_hash = ?", security.HashSensitiveToken(usedCode)).Update("is_used", true).Error; err != nil {
		t.Fatal(err)
	}
	telegram.GetSession(1).SetStep("WAITING_MARKET_SECRETS")
	var query string
	var args []any
	if err := storage.DB.Callback().Row().After("gorm:row").Register("test:record_card_lookup", func(tx *gorm.DB) {
		if sql := tx.Statement.SQL.String(); strings.Contains(sql, "invite_codes") && strings.Contains(sql, "renew_codes") && !strings.HasPrefix(sql, "EXPLAIN") {
			query = sql
			args = append(args[:0], tx.Statement.Vars...)
		}
	}); err != nil {
		t.Fatal(err)
	}
	msg := &tgbotapi.Message{MessageID: 600, From: &tgbotapi.User{ID: 1},
		Chat: &tgbotapi.Chat{ID: config.AppConfig.NoticeGroupID, Type: "supergroup"}}
	before := len(*requests)
	for _, tc := range []struct {
		text, index, key string
		wantSearches     int
	}{
		{"读书笔记", "_codes_code_hash", "code_hash=?", 2},
		{"分享读书笔记", "_marketplace_card_prefix", "<expr>=?", 3},
	} {
		query = ""
		msg.MessageID++
		msg.Text = tc.text
		start := time.Now()
		handleInteractiveMessage(bot, msg)
		t.Logf("message %q with 150,000 historical cards: %s", tc.text, time.Since(start))
		if query == "" || len(*requests) != before || treasureTestCount(t, &model.AutoDeleteMsg{}) != 0 {
			t.Fatal("normal group text did not pass through card detection")
		}
		var plan []struct{ Detail string }
		if err := storage.DB.Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		var searches int
		for _, step := range plan {
			if strings.Contains(step.Detail, tc.index) && strings.Contains(step.Detail, tc.key) {
				searches++
			}
		}
		if searches != tc.wantSearches {
			t.Fatalf("card lookup for %q did not seek %d indexes: %+v", tc.text, tc.wantSearches, plan)
		}
	}
	msg.MessageID++
	msg.Text = usedCode
	handleInteractiveMessage(bot, msg)
	if len(*requests) != before || treasureTestCount(t, &model.AutoDeleteMsg{}) != 0 {
		t.Fatal("a used card was treated as redeemable")
	}
	for _, code := range []string{liveCode, shortCode} {
		msg.MessageID++
		msg.Text = code
		handleInteractiveMessage(bot, msg)
		if err := storage.DB.Where("chat_id = ? AND message_id = ? AND delete_at <= ?", msg.Chat.ID, msg.MessageID, time.Now()).First(&model.AutoDeleteMsg{}).Error; err != nil {
			t.Fatalf("an unused card was not queued for deletion: %v", err)
		}
	}
}

func TestGroupBreakthroughOnlyAcceptsRepliesInItsOwnChat(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	const userID, firstGroup, secondGroup int64 = 1, -100100, -100200
	t.Cleanup(func() { telegram.ClearGroupSession(userID, firstGroup) })
	private := telegram.GetSession(userID)
	private.SetStep("WAITING_MARKET_SECRETS")
	group := telegram.GetGroupSession(userID, firstGroup)
	group.SetStep("WAITING_CONFIRM_BREAKTHROUGH")
	group.SetTemp("bt_mode", "USE_INVENTORY")
	send := func(chatID int64, text string) {
		handleInteractiveMessage(bot, &tgbotapi.Message{MessageID: 42, From: &tgbotapi.User{ID: userID}, Chat: &tgbotapi.Chat{ID: chatID, Type: "supergroup"}, Text: text})
	}
	before := len(*requests)
	send(firstGroup, "普通群消息")
	send(secondGroup, "确认渡劫")
	send(secondGroup, "取消")
	if len(*requests) != before || telegram.FindGroupSession(userID, firstGroup) != group || telegram.FindGroupSession(userID, secondGroup) != nil {
		t.Fatal("unrelated group inputs affected the breakthrough draft")
	}
	send(firstGroup, "取消")
	if telegram.FindGroupSession(userID, firstGroup) != nil || len(*requests) != before+1 {
		t.Fatal("cancellation in the initiating group did not clear its draft")
	}
	if telegram.GetSession(userID) != private || private.GetStep() != "WAITING_MARKET_SECRETS" {
		t.Fatal("group breakthrough changed the private marketplace draft")
	}
}

func TestBreakthroughMenuRestartRequiresReplyToNewQuote(t *testing.T) {
	bot, requests := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	if err := storage.DB.AutoMigrate(&model.CultivationRealmConfig{}, &model.CultivationMinorRealmConfig{}, &model.BreakthroughConfig{},
		&model.Inventory{}, &model.BreakthroughAttempt{}, &model.BreakthroughRitual{}, &model.SectMember{}); err != nil {
		t.Fatal(err)
	}
	if err := game.SeedDefaultCultivationConfigs(); err != nil {
		t.Fatal(err)
	}
	setPrice := func(points int) {
		t.Helper()
		if err := storage.DB.Model(&model.BreakthroughConfig{}).Where("from_major_realm = ?", 2).Update("points_cost", points).Error; err != nil {
			t.Fatal(err)
		}
		if err := game.ReloadCultivationRules(); err != nil {
			t.Fatal(err)
		}
	}
	setPrice(200)
	t.Cleanup(func() { setPrice(200) })
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 1).Update("points", 500).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.Cultivation{UserID: 1, MajorRealm: 2, MinorRealm: 9, TotalAudioTime: 150, TribulationFails: 3}).Error; err != nil {
		t.Fatal(err)
	}
	open := func(price int) *tgbotapi.Message {
		t.Helper()
		cb := groupReplyAdminCallback("unused")
		cb.Data = "menu:cmd:breakthrough"
		if !handleMenuCallback(bot, cb) {
			t.Fatal("breakthrough menu command was not handled")
		}
		message := (*requests)[len(*requests)-1].fields["text"]
		if !strings.Contains(message, fmt.Sprintf("%d` 积分代购", price)) {
			t.Fatalf("expected a %d-point quote, got %q", price, message)
		}
		return &tgbotapi.Message{MessageID: len(*requests), From: &bot.Self, Text: message}
	}
	oldQuote := open(200)
	setPrice(250)
	newQuote := open(250)
	msg := groupReplyAdminMessage("确认代购并渡劫")
	for _, reply := range []*tgbotapi.Message{nil, oldQuote} {
		msg.ReplyToMessage = reply
		handleInteractiveMessage(bot, msg)
		if n, points := treasureTestCount(t, &model.BreakthroughAttempt{}), treasureTestBalance(t, 1); n != 0 || points != 500 {
			t.Fatalf("stale confirmation recorded %d attempts and changed balance to %d", n, points)
		}
	}
	msg.ReplyToMessage = newQuote
	handleInteractiveMessage(bot, msg)
	var attempt model.BreakthroughAttempt
	if err := storage.DB.Where("user_id = ?", 1).First(&attempt).Error; err != nil || attempt.ResourceCostPoints != 250 {
		t.Fatalf("latest quote did not settle at 250 points: %+v, %v", attempt, err)
	}
	draft := telegram.GetSession(1)
	draft.SetStep("WAITING_MARKET_NAME")
	for _, text := range []string{"确认代购并渡劫", "取消"} {
		msg.Text = text
		handleInteractiveMessage(bot, msg)
		if telegram.FindSession(1) != draft || draft.GetStep() != "WAITING_MARKET_NAME" || draft.GetTemp("market_name") != "" {
			t.Fatalf("%q on an expired quote changed the marketplace draft", text)
		}
	}
}

func TestPrivateBreakthroughIgnoresCancellationOfOldPrompt(t *testing.T) {
	bot, _ := groupReplyFixture(t)
	config.AppConfig.NoticeGroupID = 0
	session := telegram.GetSession(1)
	session.SetStep("WAITING_CONFIRM_BREAKTHROUGH")
	session.SetTemp("bt_prompt_id", "20")
	msg := groupReplyAdminMessage("取消")
	msg.ReplyToMessage = &tgbotapi.Message{MessageID: 19}
	handleInteractiveMessage(bot, msg)
	if telegram.FindSession(1) != session || session.GetStep() != "WAITING_CONFIRM_BREAKTHROUGH" {
		t.Fatal("stale cancellation cleared the current private breakthrough prompt")
	}
	msg.ReplyToMessage.MessageID = 20
	handleInteractiveMessage(bot, msg)
	if telegram.FindSession(1) != nil {
		t.Fatal("current private breakthrough prompt was not cancelled")
	}
}

func TestGroupBookRequestCallbackCannotReplacePrivateDraft(t *testing.T) {
	bot, _ := groupReplyFixture(t)
	if err := storage.DB.AutoMigrate(&model.BookRequest{}); err != nil {
		t.Fatal(err)
	}
	req := model.BookRequest{UserID: 2, Status: "claimed", AssigneeID: 1}
	if err := storage.DB.Create(&req).Error; err != nil {
		t.Fatal(err)
	}
	session := telegram.GetSession(1)
	session.SetStep("WAITING_MARKET_SECRETS")
	books.HandleBookRequestCallback(bot, &tgbotapi.CallbackQuery{
		ID: "group-book-callback", From: &tgbotapi.User{ID: 1}, Data: fmt.Sprintf("br_note_%d", req.ID),
		Message: &tgbotapi.Message{MessageID: 42, Chat: &tgbotapi.Chat{ID: config.AppConfig.NoticeGroupID, Type: "supergroup"}},
	})
	if telegram.GetSession(1) != session || session.GetStep() != "WAITING_MARKET_SECRETS" {
		t.Fatal("book callback in a group changed the private marketplace draft")
	}
}
