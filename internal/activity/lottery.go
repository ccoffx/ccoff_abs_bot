package activity

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/announcements"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/security"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

const (
	lotteryModeCount = "count"
	lotteryModeTime  = "time"

	lotteryStatusActive  = "active"
	lotteryStatusDrawing = "drawing"
	lotteryStatusDrawn   = "drawn"
	lotteryStatusClosed  = "closed"

	lotteryWinnerPending = "pending"
	lotteryWinnerClaimed = "claimed"
	lotteryWinnerExpired = "expired"

	lotteryPrizePoints     = "points"
	lotteryPrizeInvite     = "invite"
	lotteryPrizeRenew      = "renew"
	lotteryPrizeWhitelist  = "whitelist"
	lotteryPrizePill       = "pill"
	lotteryPrizeManual     = "manual_contact"
	lotteryPrizeCustomCode = "custom_code"

	lotteryClaimValidDuration = 24 * time.Hour
	lotteryReadAttempts       = 3

	lotteryCustomCodeMaxRunes = 200
	lotteryPrizeNameMaxRunes  = 80
)

func createLotteryClaimLogInTx(tx *gorm.DB, logEntry *model.LotteryClaimLog) error {
	if tx == nil || logEntry == nil {
		return fmt.Errorf("LOTTERY_CLAIM_LOG_INVALID")
	}
	entry := *logEntry
	entry.Action = textfmt.FormatPlainValue(entry.Action)
	entry.Detail = textfmt.FormatPlainValue(entry.Detail)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("LOTTERY_CLAIM_LOG_CREATE_MISSED")
	}
	return nil
}

func createLotteryActivityInTx(tx *gorm.DB, activity *model.LotteryActivity) error {
	if tx == nil || activity == nil {
		return fmt.Errorf("LOTTERY_ACTIVITY_INVALID")
	}
	entry := *activity
	if config.AppConfig != nil && entry.AnnounceChatID == 0 {
		entry.AnnounceChatID = announcements.Target()
		entry.AnnounceIsChannel = config.AppConfig.AnnouncementChannelID != 0
		if entry.AnnounceIsChannel {
			entry.AnnounceReminderGroupID = config.AppConfig.NoticeGroupID
		}
	}
	entry.Title = textfmt.LotteryDisplayText(entry.Title, 80, "-")
	entry.Mode = textfmt.FormatPlainValue(entry.Mode)
	entry.Status = textfmt.FormatPlainValue(entry.Status)
	entry.CreatedBy = textfmt.FormatPlainValue(entry.CreatedBy)
	entry.ResultNote = textfmt.FormatPlainValue(entry.ResultNote)
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("LOTTERY_ACTIVITY_CREATE_MISSED")
	}
	*activity = entry
	return nil
}

func createLotteryPrizeInTx(tx *gorm.DB, prize *model.LotteryPrize) error {
	if tx == nil || prize == nil {
		return fmt.Errorf("LOTTERY_PRIZE_INVALID")
	}
	entry := *prize
	entry.PrizeType = textfmt.FormatPlainValue(entry.PrizeType)
	entry.DisplayName = textfmt.LotteryDisplayText(entry.DisplayName, 80, "")
	if entry.PrizeType == lotteryPrizeCustomCode {
		if entry.Quantity != 1 || !strings.HasPrefix(strings.TrimSpace(entry.SecretEncrypted), "gcm$") {
			return fmt.Errorf("LOTTERY_CUSTOM_CODE_PRIZE_INVALID")
		}
	} else if strings.TrimSpace(entry.SecretEncrypted) != "" {
		return fmt.Errorf("LOTTERY_PRIZE_UNEXPECTED_SECRET")
	}
	res := tx.Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("LOTTERY_PRIZE_CREATE_MISSED")
	}
	*prize = entry
	return nil
}

func createLotteryParticipantInTx(tx *gorm.DB, participant *model.LotteryParticipant) error {
	if tx == nil || participant == nil {
		return fmt.Errorf("LOTTERY_PARTICIPANT_INVALID")
	}
	entry := *participant
	entry.UserName = textfmt.FormatPlainValue(entry.UserName)
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrLotteryAlreadyJoined
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("LOTTERY_PARTICIPANT_CREATE_MISSED")
	}
	*participant = entry
	return nil
}

func createLotteryWinnerInTx(tx *gorm.DB, winner *model.LotteryWinner) (bool, error) {
	if tx == nil || winner == nil {
		return false, fmt.Errorf("LOTTERY_WINNER_INVALID")
	}
	entry := *winner
	entry.UserName = textfmt.FormatPlainValue(entry.UserName)
	entry.PrizeType = textfmt.FormatPlainValue(entry.PrizeType)
	entry.Status = textfmt.FormatPlainValue(entry.Status)
	entry.PrizeCodePreview = textfmt.FormatPlainValue(entry.PrizeCodePreview)
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return false, nil
		}
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, fmt.Errorf("LOTTERY_WINNER_CREATE_MISSED")
	}
	*winner = entry
	return true, nil
}

func createLotteryLocalUserIfMissingInTx(tx *gorm.DB, user *model.User) error {
	if tx == nil || user == nil {
		return fmt.Errorf("LOTTERY_LOCAL_USER_INVALID")
	}
	entry := *user
	entry.Username = textfmt.FormatPlainValue(entry.Username)
	if entry.TelegramID == 0 {
		return fmt.Errorf("LOTTERY_LOCAL_USER_INVALID")
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	*user = entry
	return nil
}

type lotteryPrizeSpec struct {
	PrizeType       string
	Amount          int
	Quantity        int
	DisplayName     string
	SecretValue     string
	SecretEncrypted string
	SecretPreview   string
}

type lotteryDrawWinnerInfo struct {
	WinnerID    uint
	UserID      int64
	UserName    string
	PrizeType   string
	Amount      int
	DisplayName string
}

func HandleLotteryCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState, role string) bool {
	if bot == nil || msg == nil || msg.From == nil || msg.Chat == nil || session == nil {
		return false
	}

	if msg.Chat.IsPrivate() && strings.HasPrefix(session.GetStep(), "WAITING_LOTTERY_") {
		handleLotteryCreateStep(bot, msg, text, session, role)
		return true
	}

	userID := msg.From.ID
	chatID := msg.Chat.ID
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}

	if !msg.Chat.IsPrivate() {
		switch {
		case trimmed == "/lottery" || trimmed == "积分抽奖" || trimmed == "抽奖列表":
			telegram.RegisterIncomingGroupCommandForAutoDelete(msg)
			showActiveLotteries(bot, chatID)
			return true
		}
		return false
	}

	if role == "super_admin" {
		switch {
		case trimmed == "🎲 积分抽奖" || trimmed == "抽奖管理":
			showLotteryAdminHelp(bot, chatID)
			return true
		case trimmed == "创建积分抽奖" || trimmed == "创建抽奖":
			startLotteryCreateWizard(bot, msg, session)
			return true
		case strings.HasPrefix(trimmed, "抽奖详情"):
			handleLotteryDetailCommand(bot, chatID, trimmed)
			return true
		case strings.HasPrefix(trimmed, "强制开奖"):
			handleForceDrawLotteryCommand(bot, chatID, userID, trimmed)
			return true
		case strings.HasPrefix(trimmed, "取消抽奖"):
			handleCancelLotteryCommand(bot, chatID, userID, trimmed)
			return true
		}
	}

	switch {
	case trimmed == "/lottery" || trimmed == "积分抽奖" || trimmed == "抽奖列表":
		showLotteryList(bot, chatID, role == "super_admin")
		return true
	default:
		return false
	}
}

func startLotteryCreateWizard(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, session *telegram.SessionState) {
	if !telegram.RequireSuperAdmin(bot, msg.Chat.ID, msg.From.ID) {
		return
	}
	session.SetTemp("lottery_title", "积分抽奖 "+time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05"))
	session.SetStep("WAITING_LOTTERY_MODE")
	telegram.SendPlainText(bot, msg.Chat.ID, "🎲 创建积分抽奖\n\n活动名称自动生成，用户通过按钮参与和领奖。\n第一步：请选择开奖模式。\n\n发送："+textfmt.Copyable("人数")+"\n或发送："+textfmt.Copyable("时间")+"\n发送“"+textfmt.Copyable("取消")+"”可退出。")
	telegram.UserSessions.Store(msg.From.ID, session)
}

func showLotteryAdminHelp(bot *tgbotapi.BotAPI, chatID int64) {
	commands := []string{"创建积分抽奖", "抽奖列表", "抽奖详情 1", "强制开奖 1", "取消抽奖 1"}
	var b strings.Builder
	b.WriteString("🎲 积分抽奖管理\n\n可用命令（示例编号请替换）：\n")
	for _, command := range commands {
		b.WriteString(textfmt.Copyable(command) + "\n")
	}
	b.WriteString("\n用户点击活动按钮参与，中奖后点击「领取奖励」按钮私聊领奖。")
	telegram.SendPlainText(bot, chatID, b.String())
}

func handleLotteryCreateStep(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, session *telegram.SessionState, role string) {
	chatID := msg.Chat.ID
	userID := msg.From.ID
	text = strings.TrimSpace(text)

	if text == "取消" {
		telegram.ClearSession(userID)
		telegram.SendMenu(bot, chatID, "已取消创建积分抽奖。", telegram.SuperAdminMenu)
		return
	}

	if role != "super_admin" {
		telegram.ClearSession(userID)
		telegram.SendPlainText(bot, chatID, "❌ 权限不足：创建抽奖仅限超级管理员。")
		return
	}

	switch session.GetStep() {
	case "WAITING_LOTTERY_MODE":
		if text == "人数" || text == "1" {
			session.SetTemp("lottery_mode", lotteryModeCount)
			session.SetStep("WAITING_LOTTERY_LIMIT")
			telegram.SendPlainText(bot, chatID, "第二步：请输入满多少人开奖，范围 2-100000：")
			return
		}
		if text == "时间" || text == "2" {
			session.SetTemp("lottery_mode", lotteryModeTime)
			session.SetStep("WAITING_LOTTERY_DRAW_MINUTES")
			telegram.SendPlainText(bot, chatID, "第二步：请输入开奖时间。\n\n支持两种格式：\n"+"1. 分钟数"+"，例如："+textfmt.Copyable("60")+"\n2. 固定时间，例如："+textfmt.Copyable("2026-06-07 20:00:00"))
			return
		}
		telegram.SendPlainText(bot, chatID, "模式不识别，请发送“"+textfmt.Copyable("人数")+"”或“"+textfmt.Copyable("时间")+"”。")

	case "WAITING_LOTTERY_LIMIT":
		limit, err := strconv.Atoi(text)
		if err != nil || limit < 2 || limit > 100000 {
			telegram.SendPlainText(bot, chatID, "人数限制需为 2-100000 的整数，请重新输入：")
			return
		}
		session.SetTemp("lottery_limit", strconv.Itoa(limit))
		session.SetStep("WAITING_LOTTERY_ENTRY_COST")
		telegram.SendPlainText(bot, chatID, "第三步：请输入参与消耗积分，0 表示免费，范围 0-10000：")

	case "WAITING_LOTTERY_DRAW_MINUTES":
		drawAt, drawDesc, err := textfmt.ParseLotteryDrawTimeInput(text, time.Now())
		if err != nil {
			telegram.SendPlainText(bot, chatID, textfmt.FormatPlainError(err))
			return
		}
		session.SetTemp("lottery_draw_at", strconv.FormatInt(drawAt.Unix(), 10))
		session.SetTemp("lottery_draw_desc", drawDesc)
		session.SetStep("WAITING_LOTTERY_ENTRY_COST")
		telegram.SendPlainText(bot, chatID, "第三步：请输入参与消耗积分，0 表示免费，范围 0-10000：")

	case "WAITING_LOTTERY_ENTRY_COST":
		entryCost, err := strconv.Atoi(text)
		if err != nil || entryCost < 0 || entryCost > 10000 {
			telegram.SendPlainText(bot, chatID, "参与消耗积分需为 0-10000 的整数，请重新输入：")
			return
		}
		session.SetTemp("lottery_entry_cost", strconv.Itoa(entryCost))
		session.SetStep("WAITING_LOTTERY_PRIZES")
		telegram.SendPlainText(bot, chatID,
			"第四步：请在同一条消息中发送全部奖品配置，每行一种，可混合多种类型。每位中奖者随机获得一份奖品，全部奖品合计最多 100 份。\n\n"+
				"格式示例（可整块复制后修改）：\n"+
				textfmt.Copyable("积分 100 3\n续期 30 2\n邀请码 1\n白名单 1\n丹药 回气丹 1\n人工 实体纪念品 2\n卡密 Steam礼品卡|AAAA-BBBB-CCCC")+"\n\n"+
				"说明：\n"+
				"积分 100 3 = 100 积分奖品 3 份\n"+
				"续期 30 2 = 30 天续期卡 2 份\n"+
				"邀请码 1 = 邀请码 1 份\n"+
				"白名单 1 = 永久白名单卡 1 份，领取后通过「兑换白名单」使用\n"+
				"邀请码、续期卡、白名单卡均在领奖时自动生成；创建及开奖时不生成\n"+
				"丹药 回气丹 1 = 回气丹 1 份\n"+
				"人工 实体纪念品 2 = 中奖者点击「领取奖励」按钮确认后联系管理员领奖\n"+
				"卡密 奖品名称|卡密内容 = 每行导入一份自定义卡密；卡密只加密保存，中奖者点击「领取奖励」按钮私聊领取")

	case "WAITING_LOTTERY_PRIZES":
		specs, err := parseLotteryPrizeSpecs(text)
		if err != nil {
			telegram.SendPlainText(bot, chatID, "奖品配置有误："+textfmt.FormatPlainError(err)+"\n\n请重新发送奖品配置。")
			return
		}
		session.SetTemp("lottery_prizes", text)
		session.SetStep("WAITING_LOTTERY_CONFIRM")
		telegram.SendLongPlainText(bot, chatID, formatLotteryCreateConfirm(session, specs))

	case "WAITING_LOTTERY_CONFIRM":
		if text != "确认创建抽奖" {
			telegram.ClearSession(userID)
			telegram.SendPlainText(bot, chatID, "已取消创建积分抽奖。")
			return
		}
		activityID, err := createLotteryActivityFromSession(msg, session)
		if err != nil {
			telegram.ClearSession(userID)
			telegram.SendPlainText(bot, chatID, "❌ 创建失败："+textfmt.FormatPlainError(err))
			return
		}
		telegram.ClearSession(userID)
		telegram.SendPlainText(bot, chatID, fmt.Sprintf("✅ 积分抽奖创建成功，活动 ID：%d\n\n用户点击活动按钮参与和领奖。", activityID))
		announceLotteryCreated(bot, chatID, activityID)
	}
}

func parseLotteryPrizeSpecs(raw string) ([]lotteryPrizeSpec, error) {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	specs := make([]lotteryPrizeSpec, 0, len(lines))
	totalQuantity := 0
	seenCustomCodes := make(map[string]struct{})

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("每行至少需要奖品类型和数量或内容")
		}

		switch fields[0] {
		case "积分":
			if len(fields) != 3 {
				return nil, fmt.Errorf("积分格式应为：积分 100 3")
			}
			amount, err := strconv.Atoi(fields[1])
			if err != nil || amount < 1 || amount > 100000 {
				return nil, fmt.Errorf("积分奖品数量需为 1-100000")
			}
			qty, err := strconv.Atoi(fields[2])
			if err != nil || qty < 1 || qty > 100 {
				return nil, fmt.Errorf("积分奖品份数需为 1-100")
			}
			specs = append(specs, lotteryPrizeSpec{
				PrizeType:   lotteryPrizePoints,
				Amount:      amount,
				Quantity:    qty,
				DisplayName: fmt.Sprintf("%d 积分", amount),
			})
			totalQuantity += qty

		case "续期":
			if len(fields) != 3 {
				return nil, fmt.Errorf("续期格式应为：续期 30 2")
			}
			days, err := strconv.Atoi(fields[1])
			if err != nil || days < 1 || days > 365 {
				return nil, fmt.Errorf("续期天数需为 1-365")
			}
			qty, err := strconv.Atoi(fields[2])
			if err != nil || qty < 1 || qty > 100 {
				return nil, fmt.Errorf("续期卡份数需为 1-100")
			}
			specs = append(specs, lotteryPrizeSpec{
				PrizeType:   lotteryPrizeRenew,
				Amount:      days,
				Quantity:    qty,
				DisplayName: fmt.Sprintf("%d 天续期卡", days),
			})
			totalQuantity += qty

		case "邀请码":
			if len(fields) != 2 {
				return nil, fmt.Errorf("邀请码格式应为：邀请码 1")
			}
			qty, err := strconv.Atoi(fields[1])
			if err != nil || qty < 1 || qty > 100 {
				return nil, fmt.Errorf("邀请码份数需为 1-100")
			}
			specs = append(specs, lotteryPrizeSpec{
				PrizeType:   lotteryPrizeInvite,
				Amount:      1,
				Quantity:    qty,
				DisplayName: "邀请码",
			})
			totalQuantity += qty

		case "白名单", "白名单卡":
			if len(fields) != 2 {
				return nil, fmt.Errorf("白名单格式应为：白名单 1")
			}
			qty, err := strconv.Atoi(fields[1])
			if err != nil || qty < 1 || qty > 100 {
				return nil, fmt.Errorf("白名单卡份数需为 1-100")
			}
			specs = append(specs, lotteryPrizeSpec{
				PrizeType:   lotteryPrizeWhitelist,
				Amount:      1,
				Quantity:    qty,
				DisplayName: "永久白名单卡",
			})
			totalQuantity += qty

		case "丹药":
			if len(fields) != 3 {
				return nil, fmt.Errorf("丹药格式应为：丹药 回气丹 1")
			}
			itemName := strings.TrimSpace(fields[1])
			if !isLotteryPillPrizeName(itemName) {
				return nil, fmt.Errorf("不支持的丹药：%s", itemName)
			}
			qty, err := strconv.Atoi(fields[2])
			if err != nil || qty < 1 || qty > 100 {
				return nil, fmt.Errorf("丹药份数需为 1-100")
			}
			specs = append(specs, lotteryPrizeSpec{
				PrizeType:   lotteryPrizePill,
				Amount:      1,
				Quantity:    qty,
				DisplayName: itemName,
			})
			totalQuantity += qty

		case "人工", "人工领奖":
			if len(fields) < 3 {
				return nil, fmt.Errorf("人工领奖格式应为：人工 实体纪念品 2")
			}
			qty, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil || qty < 1 || qty > 100 {
				return nil, fmt.Errorf("人工领奖奖品份数需为 1-100")
			}
			name := strings.Join(fields[1:len(fields)-1], " ")
			if !validLotteryPrizeName(name) {
				return nil, fmt.Errorf("人工领奖奖品名称需为 1-%d 个字且不能包含控制字符", lotteryPrizeNameMaxRunes)
			}
			specs = append(specs, lotteryPrizeSpec{
				PrizeType:   lotteryPrizeManual,
				Amount:      1,
				Quantity:    qty,
				DisplayName: name,
			})
			totalQuantity += qty

		case "卡密", "自定义卡密":
			payload := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
			parts := strings.SplitN(payload, "|", 2)
			if len(parts) != 2 {
				return nil, fmt.Errorf("自定义卡密格式应为：卡密 Steam礼品卡|AAAA-BBBB-CCCC")
			}
			name := strings.TrimSpace(parts[0])
			secret := strings.TrimSpace(parts[1])
			if !validLotteryPrizeName(name) {
				return nil, fmt.Errorf("自定义卡密奖品名称需为 1-%d 个字且不能包含控制字符", lotteryPrizeNameMaxRunes)
			}
			if !validLotteryCustomCode(secret) {
				return nil, fmt.Errorf("自定义卡密需为 1-%d 个字且不能包含控制字符", lotteryCustomCodeMaxRunes)
			}
			if _, exists := seenCustomCodes[secret]; exists {
				return nil, fmt.Errorf("存在重复自定义卡密：%s", security.MaskSecret(secret))
			}
			seenCustomCodes[secret] = struct{}{}
			specs = append(specs, lotteryPrizeSpec{
				PrizeType:     lotteryPrizeCustomCode,
				Amount:        1,
				Quantity:      1,
				DisplayName:   name,
				SecretValue:   secret,
				SecretPreview: security.MaskSecret(secret),
			})
			totalQuantity++

		default:
			return nil, fmt.Errorf("未知奖品类型：%s", fields[0])
		}
	}

	if len(specs) == 0 {
		return nil, fmt.Errorf("至少配置一个奖品")
	}
	if totalQuantity > 100 {
		return nil, fmt.Errorf("单个活动总奖品份数最多 100")
	}
	return specs, nil
}

func validLotteryPrizeName(name string) bool {
	name = strings.TrimSpace(name)
	length := len([]rune(name))
	return length >= 1 && length <= lotteryPrizeNameMaxRunes && !textfmt.ContainsDisallowedControl(name, false)
}

func validLotteryCustomCode(code string) bool {
	code = strings.TrimSpace(code)
	length := len([]rune(code))
	return length >= 1 && length <= lotteryCustomCodeMaxRunes && !textfmt.ContainsDisallowedControl(code, false)
}

func isLotteryPillPrizeName(itemName string) bool {
	switch strings.TrimSpace(itemName) {
	case "回气丹", "青灵养气丹", "万载灵髓",
		"聚气化旋", "凝元丹", "三纹清灵丹", "斗灵丹", "皇极丹":
		return true
	default:
		return false
	}
}

func parseLotterySessionInt(session *telegram.SessionState, key string, minValue, maxValue int) (int, error) {
	raw := strings.TrimSpace(session.GetTemp(key))
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid lottery session integer: key=%s value=%s err=%w", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw), err)
	}
	if value < minValue || value > maxValue {
		return 0, fmt.Errorf("lottery session integer out of range: key=%s value=%d range=%d-%d", textfmt.FormatPlainValue(key), value, minValue, maxValue)
	}
	return value, nil
}

func parseLotterySessionUnixTime(session *telegram.SessionState, key string, now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(session.GetTemp(key))
	unixValue, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid lottery session time: key=%s value=%s err=%w", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw), err)
	}
	drawAt := time.Unix(unixValue, 0)
	if !drawAt.After(now) {
		return time.Time{}, fmt.Errorf("lottery session time is not in future: key=%s value=%s", textfmt.FormatPlainValue(key), textfmt.FormatPlainValue(raw))
	}
	return drawAt, nil
}

func formatLotteryCreateConfirm(session *telegram.SessionState, specs []lotteryPrizeSpec) string {
	mode := session.GetTemp("lottery_mode")
	modeText := "满人开奖"
	ruleText := fmt.Sprintf("满 %s 人开奖", session.GetTemp("lottery_limit"))
	if mode == lotteryModeTime {
		modeText = "定时开奖"
		ruleText = session.GetTemp("lottery_draw_desc")
	}

	var b strings.Builder
	b.WriteString("请核对抽奖活动：\n\n")
	b.WriteString("名称：" + session.GetTemp("lottery_title") + "\n")
	b.WriteString("模式：" + modeText + "\n")
	b.WriteString("规则：" + ruleText + "\n")
	entryCost, entryCostErr := parseLotterySessionInt(session, "lottery_entry_cost", 0, 10000)
	if entryCostErr != nil {
		b.WriteString("参与消耗：读取失败\n")
	} else {
		b.WriteString(fmt.Sprintf("参与消耗：%d 积分\n", entryCost))
	}
	if entryCostErr == nil && entryCost > 0 {
		b.WriteString("天道奖池：按总参与积分的 10% 注入\n")
	}
	b.WriteString("领奖期限：开奖后 24 小时\n")
	b.WriteString("私聊领奖：点击「领取奖励」按钮\n逾期未领取自动失效。\n\n")
	b.WriteString("奖品：\n")
	for _, spec := range specs {
		b.WriteString(fmt.Sprintf("- %s x %d\n", spec.DisplayName, spec.Quantity))
	}
	b.WriteString("\n确认创建请回复：" + textfmt.Copyable("确认创建抽奖") + "\n取消请回复：" + textfmt.Copyable("取消"))
	return b.String()
}
