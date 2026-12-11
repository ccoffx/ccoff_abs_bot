package game

import (
	"fmt"
	"html"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/sectbonus"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

// 排序用的键值对结构
type kv struct {
	Key   string
	Value float64
}

// 新增：用于记录书籍详细数据的结构体
type BookStat struct {
	ListenCount int
	TotalTime   float64
}

var lastDailyRun, lastWeeklyRun, lastMonthlyRun string

var leaderboardLocation = time.FixedZone("CST", 8*3600)

// ⏱️ 启动纯原生定时调度器 (无第三方依赖)
func StartLeaderboardScheduler(bot *tgbotapi.BotAPI) {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()

		for {
			now := <-ticker.C
			localNow := now.In(leaderboardLocation)
			// 设定每天早上 08:00 准时结算投递
			if localNow.Hour() == leaderboardBookPublishHour && localNow.Minute() == 0 {
				dateStr := localNow.Format("2006-01-02")

				// 1. 日榜：每天都发
				if lastDailyRun != dateStr {
					lastDailyRun = dateStr
					go GenerateAndSendLeaderboard(bot, "daily", localNow)
				}

				// 2. 周榜：每周一发
				if localNow.Weekday() == time.Monday && lastWeeklyRun != dateStr {
					lastWeeklyRun = dateStr
					go GenerateAndSendLeaderboard(bot, "weekly", localNow)
				}

				// 3. 月榜：每月 1 号发
				if localNow.Day() == 1 && lastMonthlyRun != dateStr {
					lastMonthlyRun = dateStr
					go GenerateAndSendLeaderboard(bot, "monthly", localNow)
				}
			}
		}
	}()
	log.Println("✅ 榜单自动化引擎已启动，每日 08:00 准时播报。")
}

// 📊 核心聚合并生成榜单
func GenerateAndSendLeaderboard(bot *tgbotapi.BotAPI, timeframe string, now time.Time) {
	if config.AppConfig.NoticeGroupID == 0 {
		return // 未配置大群，终止发送
	}
	localNow := now.In(leaderboardLocation)
	bookStart, bookEnd := leaderboardBookDates(timeframe, localNow)
	if bookStart == "" {
		return
	}

	var users []model.User
	// 提取所有绑定了 ABS 账号的真实用户
	if err := storage.DB.Where("abs_user_id != ''").Find(&users).Error; err != nil {
		log.Printf("⚠️ 榜单用户列表读取失败: timeframe=%s err=%s", textfmt.FormatPlainValue(timeframe), textfmt.FormatPlainError(err))
		return
	}
	if len(users) == 0 {
		return
	}

	// 确定时间过滤范围
	validDates := make(map[string]bool)
	var title string

	switch timeframe {
	case "daily":
		title = "🏆 <b>昨日净修为榜</b>"
		validDates[localNow.AddDate(0, 0, -1).Format("2006-01-02")] = true
	case "weekly":
		title = "🏆 <b>上周净修为榜</b>"
		for i := 1; i <= 7; i++ {
			validDates[localNow.AddDate(0, 0, -i).Format("2006-01-02")] = true
		}
	case "monthly":
		title = "🏆 <b>上月净修为榜</b>"
		validDates[bookStart[:7]] = true
	}
	monthPrefix := bookStart[:7]

	userTimeMap := make(map[string]float64)
	userLabels := make(map[string]string, len(users))
	for _, user := range users {
		userLabels[strconv.FormatInt(user.TelegramID, 10)] = textfmt.TelegramNameHTML(user.TelegramID, user.GroupDisplayLabel())
	}
	cultivationReadFailures := 0

	var wg sync.WaitGroup
	var dataMu sync.Mutex
	semaphore := make(chan struct{}, 5)

	// 遍历查询所有用户数据 (并发执行)
	for _, u := range users {
		wg.Add(1)
		go func(user model.User) {
			defer wg.Done()

			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			// Personal cultivation includes the ordinary daily amount, proven
			// retreat bonus and spirit fire bonus.
			cultivationHours, cultivationErr := leaderboardCultivationHours(user.TelegramID, timeframe, validDates, monthPrefix)
			if cultivationErr != nil {
				dataMu.Lock()
				cultivationReadFailures++
				dataMu.Unlock()
				return
			}
			if cultivationHours > 0 {
				dataMu.Lock()
				userTimeMap[strconv.FormatInt(user.TelegramID, 10)] += cultivationHours
				dataMu.Unlock()
			}
		}(u)
	}

	wg.Wait()
	if cultivationReadFailures > 0 {
		log.Printf("⚠️ 榜单净修为读取失败，跳过本期发送: timeframe=%s failed=%d", textfmt.FormatPlainValue(timeframe), cultivationReadFailures)
		return
	}
	bookTop, invalidBookSessions, missingBookDays, bookErr := loadLeaderboardBookTop(bookStart, bookEnd)
	if bookErr != nil {
		log.Printf("⚠️ 本地榜单书籍统计读取失败: timeframe=%s err=%s", textfmt.FormatPlainValue(timeframe), textfmt.FormatPlainError(bookErr))
	} else if missingBookDays > 0 {
		log.Printf("⚠️ 榜单书籍统计不完整: timeframe=%s missing_days=%d", textfmt.FormatPlainValue(timeframe), missingBookDays)
	}

	finalMsg := title + "\n\n"

	// 1. 排序并截断用户榜
	userTop := sortMap(userTimeMap, 10)
	if len(userTop) > 0 {
		finalMsg += "✨ <b>净修为排行榜</b>\n"
		medals := []string{"🥇", "🥈", "🥉", "4️⃣", "5️⃣", "6️⃣", "7️⃣", "8️⃣", "9️⃣", "🔟"}
		for i, kv := range userTop {
			finalMsg += fmt.Sprintf("%s %s - <code>%.2f</code> 小时\n", medals[i], userLabels[kv.Key], kv.Value)
		}
	} else {
		finalMsg += "✨ <b>净修为排行榜</b>\n🫙 本周期内暂无净修为记录...\n"
	}

	finalMsg += "\n"

	if bookErr != nil || missingBookDays > 0 {
		finalMsg += "📚 <b>万界风云书单</b>\n⏳ 书籍统计同步未完成，本期暂不展示。\n"
	} else if len(bookTop) > 0 {
		finalMsg += "📚 <b>万界风云书单 (热门追更)</b>\n"
		bookMedals := []string{"🔥", "🌟", "✨", "📖", "📖"}
		for i, book := range bookTop {
			finalMsg += fmt.Sprintf("%s 《%s》 - 收听 <code>%d</code> 次 | 累计 <code>%.1f</code> 小时\n", bookMedals[i], html.EscapeString(book.Title), book.ListenCount, book.TotalTime/3600.0)
		}
	} else {
		finalMsg += "📚 <b>万界风云书单</b>\n🫙 暂无热门书籍上榜...\n"
	}

	if invalidBookSessions > 0 {
		log.Printf("榜单已排除时长异常的书籍会话: timeframe=%s count=%d", textfmt.FormatPlainValue(timeframe), invalidBookSessions)
	}
	if bookErr == nil && missingBookDays == 0 && invalidBookSessions > 0 {
		finalMsg += fmt.Sprintf("⚠️ 本期书单已排除 %d 条时长异常的会话。\n", invalidBookSessions)
	}

	if config.AppConfig.NoticeGroupID != 0 {
		sendAndManageLeaderboardPin(bot, config.AppConfig.NoticeGroupID, finalMsg, timeframe)
	}
}

func leaderboardBookDates(timeframe string, now time.Time) (string, string) {
	now = now.In(leaderboardLocation)
	switch timeframe {
	case "daily":
		return now.AddDate(0, 0, -1).Format(time.DateOnly), now.Format(time.DateOnly)
	case "weekly":
		return now.AddDate(0, 0, -7).Format(time.DateOnly), now.Format(time.DateOnly)
	case "monthly":
		monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		return monthStart.AddDate(0, -1, 0).Format(time.DateOnly), monthStart.Format(time.DateOnly)
	}
	return "", ""
}

func normalizeLeaderboardDateKey(date string) string {
	date = strings.TrimSpace(date)
	if len(date) >= len("2006-01-02") {
		return date[:len("2006-01-02")]
	}
	return date
}

func isLeaderboardDateValid(date string, timeframe string, validDates map[string]bool, monthPrefix string) bool {
	dayKey := normalizeLeaderboardDateKey(date)
	if dayKey == "" {
		return false
	}
	if timeframe == "monthly" {
		return strings.HasPrefix(dayKey, monthPrefix)
	}
	return validDates[dayKey]
}

func leaderboardCultivationHours(userID int64, timeframe string, validDates map[string]bool, monthPrefix string) (float64, error) {
	var stats []model.DailyListeningStat
	query := storage.DB.Where("user_id = ?", userID)
	if timeframe == "monthly" {
		query = query.Where("day_key LIKE ?", monthPrefix+"-%")
	} else {
		days := make([]string, 0, len(validDates))
		for day := range validDates {
			days = append(days, day)
		}
		query = query.Where("day_key IN ?", days)
	}
	if err := query.Find(&stats).Error; err != nil {
		return 0, err
	}
	if len(stats) == 0 {
		return 0, nil
	}
	var retreats []model.SectCaveRetreat
	if err := storage.DB.Where("user_id = ?", userID).Find(&retreats).Error; err != nil {
		return 0, err
	}
	for _, retreat := range retreats {
		if err := validateSectRetreatListening(retreat); err != nil {
			return 0, err
		}
	}
	total := 0.0
	for _, stat := range stats {
		if isLeaderboardDateValid(stat.DayKey, timeframe, validDates, monthPrefix) {
			ownerBonus, err := sectbonus.DailyBonus(storage.DB, stat)
			if err != nil {
				return 0, err
			}
			total += stat.EffectiveHours + dailySectCaveRetreatBonusHours(stat, retreats) + stat.SpiritFireHours + ownerBonus
		}
	}
	return total, nil
}

// 辅助函数：字典按 Value 降序排序并截取 Top N
func sortMap(m map[string]float64, topN int) []kv {
	var ss []kv
	for k, v := range m {
		ss = append(ss, kv{k, v})
	}
	sort.Slice(ss, func(i, j int) bool {
		return ss[i].Value > ss[j].Value
	})
	if len(ss) > topN {
		ss = ss[:topN]
	}
	return ss
}

// =========================================================================
// 🏆 榜单专属：全自动动态置顶与新老替换引擎 (永久留存版)
// =========================================================================
func sendAndManageLeaderboardPin(bot *tgbotapi.BotAPI, chatID int64, text string, timeframe string) {
	if bot == nil || chatID == 0 {
		return
	}
	if telegram.EnqueueTelegramAsync(telegram.TelegramAsyncJob{
		Kind:        "leaderboard_pin",
		DedupeKey:   "leaderboard_pin:" + timeframe,
		Priority:    telegram.TelegramAsyncPriorityNormal,
		MaxAttempts: 1,
		Send: func() error {
			return sendAndManageLeaderboardPinSync(bot, chatID, text, timeframe)
		},
	}) {
		return
	}

	log.Printf("⚠️ [%s] 榜单发送异步入队失败，改为同步发送", textfmt.FormatPlainValue(timeframe))
	if err := sendAndManageLeaderboardPinSync(bot, chatID, text, timeframe); err != nil {
		log.Printf("❌ 【天机阁异常】[%s] 榜单同步发送失败: %s", textfmt.FormatPlainValue(timeframe), textfmt.FormatTelegramSendError(err))
	}
}

func sendAndManageLeaderboardPinSync(bot *tgbotapi.BotAPI, chatID int64, text string, timeframe string) error {
	if storage.DB == nil {
		return fmt.Errorf("LEADERBOARD_DB_UNAVAILABLE")
	}
	configKey := "pinned_leaderboard_" + timeframe

	storedID, err := storage.GetSystemConfigStringChecked(configKey)
	if err != nil {
		return fmt.Errorf("read leaderboard pin state: %w", err)
	}
	oldMsgID := 0
	if storedID = strings.TrimSpace(storedID); storedID != "" {
		oldMsgID, err = strconv.Atoi(storedID)
		if err != nil || oldMsgID < 0 {
			return fmt.Errorf("invalid leaderboard pin state: key=%s value=%s", configKey, textfmt.FormatPlainValue(storedID))
		}
	}

	msg := telegram.NewHTMLMessage(chatID, text)
	sentMsg, err := telegram.SendNoAutoDelete(bot, msg)
	if err != nil {
		log.Printf("❌ 【天机阁异常】新一期 [%s] 榜单发送失败: %s", textfmt.FormatPlainValue(timeframe), textfmt.FormatTelegramSendError(err))
		return err
	}

	// Keep the previous pin until its replacement is pinned and persisted.
	pinCfg := tgbotapi.PinChatMessageConfig{
		ChatID:              chatID,
		MessageID:           sentMsg.MessageID,
		DisableNotification: true, // 🚨 关键：开启静默置顶
	}

	if _, pinErr := bot.Request(pinCfg); pinErr != nil {
		log.Printf("⚠️ 【天道受限】榜单置顶失败！请检查 Bot 是否在群内拥有「置顶消息」的管理员特权: %s", textfmt.FormatTelegramSendError(pinErr))
		return pinErr
	}

	newValue := strconv.Itoa(sentMsg.MessageID)
	if err := storage.SetSystemConfigStringChecked(configKey, newValue); err != nil {
		log.Printf("⚠️ 榜单置顶状态写入失败: key=%s value=%s err=%s", textfmt.FormatPlainValue(configKey), textfmt.FormatPlainValue(newValue), textfmt.FormatPlainError(err))
		return err
	}
	if oldMsgID > 0 && oldMsgID != sentMsg.MessageID {
		unpinCfg := tgbotapi.UnpinChatMessageConfig{ChatID: chatID, MessageID: oldMsgID}
		if _, err := bot.Request(unpinCfg); err != nil && !telegram.IsTerminalTelegramUnpinError(err) {
			log.Printf("⚠️ [%s] 取消旧榜单置顶失败: chat=%d message_id=%d err=%s", textfmt.FormatPlainValue(timeframe), chatID, oldMsgID, textfmt.FormatTelegramSendError(err))
			return err
		}
	}

	log.Printf("✅ 【天道榜单巡查】[%s] 榜单交接顺利完成，新置顶 ID: %s", textfmt.FormatPlainValue(timeframe), textfmt.FormatPlainValue(newValue))
	return nil
}
