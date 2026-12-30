package activity

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func setupArena(t *testing.T) string {
	t.Helper()
	path := setupTribulationTestDB(t)
	db := storage.DB
	if err := db.AutoMigrate(&model.ArenaRound{}, &model.ArenaEntry{}, &model.ListeningAbuseRecord{}, &model.SystemConfig{}, &model.RedPacket{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE UNIQUE INDEX arena_test_config ON system_configs(key) WHERE deleted_at IS NULL").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE users SET abs_user_id=username").Error; err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 12; i++ {
		if err := db.Create(&model.Cultivation{UserID: i, MajorRealm: 2}).Error; err != nil {
			t.Fatal(err)
		}
	}
	return path
}
func arenaTestOpen(t *testing.T, cost int, opponent int64, now time.Time) model.ArenaRound {
	t.Helper()
	r, err := createArena(-100, cost, model.ArenaEntry{UserID: 1}, model.ArenaEntry{UserID: opponent}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = activateArena(r.ID, 123, now); err != nil {
		t.Fatal(err)
	}
	a, err := loadArenaPanel(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a.ArenaRound
}
func arenaTestCB(r model.ArenaRound, uid int64, action string) *tgbotapi.CallbackQuery {
	return &tgbotapi.CallbackQuery{ID: "test", Data: fmt.Sprintf("arena:%d:%d:%s", r.ID, r.Stage, action), From: &tgbotapi.User{ID: uid, FirstName: fmt.Sprintf("玩家%d", uid)}, Message: &tgbotapi.Message{MessageID: r.MessageID, Chat: &tgbotapi.Chat{ID: r.ChatID, Type: "supergroup"}}}
}
func testPlay(t *testing.T, r model.ArenaRound, uid int64, now time.Time, actions ...string) string {
	t.Helper()
	var answer string
	for _, action := range actions {
		var err error
		answer, err = arenaAction(nil, arenaTestCB(r, uid, action), now)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	return answer
}
func TestArenaPayouts(t *testing.T) {
	for n, want := range map[int][]int{2: nil, 3: {14}, 5: {23}, 6: {19, 8}, 10: {32, 13}, 11: {25, 15, 10}, 15: {34, 20, 14}, 50: {113, 67, 45}} {
		_, p := fatePrizes(n)
		if !slices.Equal(p, want) {
			t.Fatalf("n=%d got %v want %v", n, p, want)
		}
	}
	for n := 3; n < 10000; n++ {
		fee, p := fatePrizes(n)
		total := fee
		for _, v := range p {
			total += v
		}
		if total != 5*n || fee != 5*n/10 {
			t.Fatalf("n=%d total=%d fee=%d", n, total, fee)
		}
	}
}
func TestArenaFateRestartAndRetry(t *testing.T) {
	path := setupArena(t)
	now := time.Now()
	r := arenaTestOpen(t, 5, 0, now)
	if _, err := createArena(-100, 5, model.ArenaEntry{UserID: 2}, model.ArenaEntry{}, now); err == nil {
		t.Fatal("overlapping draws")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := arenaAction(nil, arenaTestCB(r, 1, "join"), now)
			if err != nil && !errors.Is(err, arenaDuplicate) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for i := int64(2); i <= 12; i++ {
		testPlay(t, r, i, now, "join")
	}
	if tribulationTestBalance(t, 1) != 95 {
		t.Fatal("duplicate charge")
	}
	a, err := loadArenaPanel(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := a.render()
	if strings.Contains(body, "玩家") || !strings.Contains(body, "12 人参与") {
		t.Fatal(body)
	}
	if _, err = arenaAction(nil, arenaTestCB(r, 1, "join"), r.ExpiresAt); !errors.Is(err, arenaExpired) {
		t.Fatal(err)
	}
	if err = advanceArena(r.ID, r.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	before, err := arenaEntries(storage.DB, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.DB.Create(&model.SystemConfig{Key: "fusion_pool_points", Value: "bad"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = payArena(r.ID); err == nil {
		t.Fatal("expected rollback")
	}
	if tribulationTestCount(t, &model.PointTransaction{}) != 12 {
		t.Fatal("partially paid")
	}
	storage.DB = openTribulationTestDB(t, path)
	if err = storage.DB.Exec("UPDATE system_configs SET value='294' WHERE key='fusion_pool_points'").Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = settleArenas(nil, r.ExpiresAt); err != nil {
			t.Fatal(err)
		}
	}
	if tribulationTestCount(t, &model.RedPacket{}) != 1 || tribulationTestCount(t, &model.PointTransaction{}) != 15 {
		t.Fatal("wrong number of rewards or pool bursts")
	}
	after, err := arenaEntries(storage.DB, r.ID)
	if err != nil || !slices.Equal(before, after) {
		t.Fatalf("draw changed %v", err)
	}
	a, err = loadArenaPanel(r.ID)
	if err != nil || len(a.players) != 10 || a.players[0].Reward != 27 || a.PoolPoints != 6 {
		t.Fatalf("%+v %v", a, err)
	}
	testPlay(t, r, 1, now, "page1")
	a, err = loadArenaPanel(r.ID)
	if err != nil || len(a.players) != 2 || a.players[0].Place != 11 {
		t.Fatalf("%+v %v", a, err)
	}
	if s := testPlay(t, r, 1, now, "result"); !strings.Contains(s, "天命值") {
		t.Fatal(s)
	}
	arenaTestOpen(t, 5, 0, r.ExpiresAt)
}

func TestArenaFateRefundAndChecks(t *testing.T) {
	setupArena(t)
	now := time.Now()
	r := arenaTestOpen(t, 5, 0, now)
	for _, query := range []string{"UPDATE users SET account_type='trial' WHERE telegram_id=3", "UPDATE users SET is_suspended=1 WHERE telegram_id=4", "UPDATE cultivations SET major_realm=1 WHERE user_id=5", "UPDATE users SET points=4 WHERE telegram_id=6"} {
		if err := storage.DB.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := int64(3); i <= 6; i++ {
		if _, err := arenaAction(nil, arenaTestCB(r, i, "join"), now); err == nil {
			t.Fatalf("allowed %d", i)
		}
	}
	for i := int64(1); i <= 2; i++ {
		testPlay(t, r, i, now, "join")
	}
	if err := settleArenas(nil, r.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	if tribulationTestBalance(t, 1) != 100 || tribulationTestBalance(t, 2) != 100 || tribulationTestCount(t, &model.PointTransaction{}) != 4 || tribulationTestCount(t, &model.SystemConfig{}) != 0 {
		t.Fatal("refund")
	}
}

func TestArenaDuelAndRematch(t *testing.T) {
	setupArena(t)
	f := newTribulationTelegramFixture(t)
	now := time.Now()
	r := arenaTestOpen(t, 10, 2, now)
	if _, err := createArena(-101, 10, model.ArenaEntry{UserID: 3}, model.ArenaEntry{UserID: 1}, now); !errors.Is(err, arenaBusy) {
		t.Fatal(err)
	}
	foreignChat, foreignMessage := arenaTestCB(r, 2, "accept"), arenaTestCB(r, 2, "accept")
	foreignChat.Message.Chat.ID = -101
	foreignMessage.Message.MessageID++
	for _, cb := range []*tgbotapi.CallbackQuery{arenaTestCB(r, 1, "accept"), arenaTestCB(r, 3, "accept"), foreignChat, foreignMessage} {
		if _, err := arenaAction(nil, cb, now); err == nil {
			t.Fatal("invalid acceptance")
		}
	}
	testPlay(t, r, 2, now, "accept")
	if _, err := arenaAction(nil, arenaTestCB(r, 2, "accept"), now); err == nil {
		t.Fatal("double accept")
	}
	if tribulationTestBalance(t, 1) != 90 || tribulationTestBalance(t, 2) != 90 {
		t.Fatal("wrong charge")
	}
	testPlay(t, r, 1, now, "random", "reset", "60")
	if _, err := arenaAction(nil, arenaTestCB(r, 1, "50"), now); err == nil {
		t.Fatal("overspent")
	}
	testPlay(t, r, 1, now, "40", "confirm")
	if _, err := arenaAction(nil, arenaTestCB(r, 1, "reset"), now); err == nil {
		t.Fatal("unlocked")
	}
	if s := testPlay(t, r, 2, now, "view"); strings.Contains(s, "60") {
		t.Fatal("leaked moves")
	}
	a, err := loadArenaPanel(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := a.render()
	if strings.Contains(body, "60 / 40") || !strings.Contains(body, "已锁定") {
		t.Fatal(body)
	}
	testPlay(t, r, 2, now, "10", "20", "confirm")
	if err = settleArenas(nil, now); err != nil {
		t.Fatal(err)
	}
	a, err = loadArenaPanel(r.ID)
	if err != nil || a.Status != arenaClosed || a.PoolPoints != 2 || tribulationTestBalance(t, 1) != 108 || tribulationTestBalance(t, 2) != 90 {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err = arenaAction(f.bot, arenaTestCB(r, 2, "again"), now); err != nil {
		t.Fatal(err)
	}
	a, err = loadArenaPanel(r.ID + 1)
	if err != nil || a.Status != arenaOpen || a.Cost != 10 || a.players[0].UserID != 2 || tribulationTestBalance(t, 2) != 90 {
		t.Fatalf("%+v %v", a, err)
	}
	testPlay(t, a.ArenaRound, 1, now, "decline")
}

func TestArenaDuelTiesAndTimeout(t *testing.T) {
	setupArena(t)
	now := time.Now()
	r := arenaTestOpen(t, 5, 2, now)
	testPlay(t, r, 2, now, "accept")
	for i := 1; i <= 3; i++ {
		for _, id := range []int64{1, 2} {
			testPlay(t, r, id, now, "30", "40", "confirm")
		}
		if err := settleArenas(nil, now); err != nil {
			t.Fatal(err)
		}
		if _, err := arenaAction(nil, arenaTestCB(r, 1, "50"), now); err == nil {
			t.Fatal("old stage accepted")
		}
		r.Stage++
	}
	a, err := loadArenaPanel(r.ID)
	if err != nil || a.Status != arenaClosed || a.PoolPoints != 1 || !strings.Contains(a.Reason, "天命") || tribulationTestCount(t, &model.PointTransaction{}) != 3 {
		t.Fatalf("%+v %v", a, err)
	}
	r = arenaTestOpen(t, 20, 2, now)
	testPlay(t, r, 2, now, "accept")
	testPlay(t, r, 1, now, "100")
	testPlay(t, r, 2, now, "0", "50", "confirm")
	if err = settleArenas(nil, r.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	a, err = loadArenaPanel(r.ID)
	if err != nil || a.Status != arenaClosed || !a.players[0].Auto || a.players[1].Reward != 36 {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestArenaInvitationRecheck(t *testing.T) {
	setupArena(t)
	now := time.Now()
	for _, cost := range []int{0, 1, 9, 25, 100} {
		if _, err := createArena(-100, cost, model.ArenaEntry{UserID: 1}, model.ArenaEntry{UserID: 2}, now); !errors.Is(err, arenaStake) {
			t.Fatal(cost, err)
		}
	}
	r := arenaTestOpen(t, 15, 2, now)
	if err := storage.DB.Exec("UPDATE users SET points=14 WHERE telegram_id=2").Error; err != nil {
		t.Fatal(err)
	}
	if s := testPlay(t, r, 2, now, "accept"); !strings.Contains(s, "取消") {
		t.Fatal(s)
	}
	if _, err := createArena(-100, 15, model.ArenaEntry{UserID: 1}, model.ArenaEntry{UserID: 2}, now); !errors.Is(err, arenaPoor) {
		t.Fatal(err)
	}
	r = arenaTestOpen(t, 10, 2, now)
	if err := settleArenas(nil, r.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	if tribulationTestCount(t, &model.PointTransaction{}) != 0 {
		t.Fatal("charged before acceptance")
	}
	arenaTestOpen(t, 10, 2, r.ExpiresAt)
}

func TestArenaTelegramPanels(t *testing.T) {
	setupArena(t)
	f := newTribulationTelegramFixture(t)
	msg := &tgbotapi.Message{MessageID: 5, From: &tgbotapi.User{ID: 1, FirstName: "红<一>"}, Chat: &tgbotapi.Chat{ID: -100, Type: "supergroup"}}
	if !HandleArenaCommand(f.bot, msg, "天命对决") {
		t.Fatal("missing command")
	}
	a, err := loadArenaPanel(1)
	if err != nil {
		t.Fatal(err)
	}
	if err = refreshArenas(f.bot); err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 3; i++ {
		if !HandleArenaCallback(f.bot, arenaTestCB(a.ArenaRound, i, "join")) {
			t.Fatal("missing callback")
		}
	}
	if err = refreshArenas(f.bot); err != nil {
		t.Fatal(err)
	}
	if len(f.panels) != 1 || len(f.answers) != 3 || len(f.edits) != 2 || !strings.Contains(f.edits[1], "3 人参与") || strings.Contains(f.edits[1], "玩家") {
		t.Fatalf("%+v", f)
	}
	if err = settleArenas(nil, a.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	f.editError = "temporary error"
	if err = editArena(f.bot, 1); err == nil {
		t.Fatal("expected telegram failure")
	}
	f.editError = ""
	if err = refreshArenas(f.bot); err != nil {
		t.Fatal(err)
	}
	if len(f.panels) != 1 || len(f.edits) != 3 || !strings.Contains(f.edits[2], "已派 14 分") {
		t.Fatalf("%v", f.edits)
	}
	msg.ReplyToMessage = &tgbotapi.Message{From: &tgbotapi.User{ID: 2, FirstName: "蓝&二"}}
	if !HandleArenaCommand(f.bot, msg, "斗法 15") {
		t.Fatal("missing command")
	}
	a, err = loadArenaPanel(2)
	if err != nil || a.Cost != 15 {
		t.Fatalf("%+v %v", a, err)
	}
	if err = refreshArenas(f.bot); err != nil {
		t.Fatal(err)
	}
	if len(f.panels) != 2 || !strings.Contains(f.panels[1], "蓝&amp;二") {
		t.Fatal(f.panels)
	}
	for _, step := range []struct {
		uid     int64
		actions []string
	}{
		{2, []string{"accept"}},
		{1, []string{"50", "50", "confirm"}},
		{2, []string{"0", "0", "confirm"}},
	} {
		for _, action := range step.actions {
			HandleArenaCallback(f.bot, arenaTestCB(a.ArenaRound, step.uid, action))
		}
		if err = refreshArenas(f.bot); err != nil {
			t.Fatal(err)
		}
	}
	if err = settleArenas(nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = refreshArenas(f.bot); err != nil {
		t.Fatal(err)
	}
	if len(f.panels) != 2 || !strings.Contains(f.edits[len(f.edits)-1], "净赚 12 分") {
		t.Fatal(f.edits)
	}
}

func TestArenaDuelAtomicDebit(t *testing.T) {
	setupArena(t)
	now := time.Now()
	r := arenaTestOpen(t, 20, 2, now)
	if err := storage.DB.Exec("CREATE TRIGGER fail_second_debit BEFORE INSERT ON point_transactions WHEN NEW.user_id=2 BEGIN SELECT RAISE(ABORT,'fail debit'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := arenaAction(nil, arenaTestCB(r, 2, "accept"), now); err == nil {
		t.Fatal("expected failed debit")
	}
	if tribulationTestBalance(t, 1) != 100 || tribulationTestBalance(t, 2) != 100 || tribulationTestCount(t, &model.PointTransaction{}) != 0 {
		t.Fatal("partial charge")
	}
	if err := storage.DB.Exec("DROP TRIGGER fail_second_debit").Error; err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = arenaAction(nil, arenaTestCB(r, 2, "accept"), now) }()
	}
	wg.Wait()
	if tribulationTestBalance(t, 1) != 80 || tribulationTestBalance(t, 2) != 80 || tribulationTestCount(t, &model.PointTransaction{}) != 2 {
		t.Fatal("incorrect charge after retry")
	}
}
