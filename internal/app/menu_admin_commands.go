package app

import (
	"fmt"
	"log"
	"strings"
	"time"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/config"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) menuAdmin() bool {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	role := r.role
	if strings.Contains(text, "监控") || strings.Contains(text, "操控") || strings.Contains(text, "生成") || strings.Contains(text, "模拟过期") || strings.Contains(text, "价格") || strings.Contains(text, "查询") || strings.Contains(text, "封禁") || strings.Contains(text, "暂停") || strings.Contains(text, "删除用户") || strings.Contains(text, "查码") {

		if role != "super_admin" && role != "admin" {
			telegram.ReplyText(bot, chatID, "❌ 权限不足，拒绝越权访问。")
			return true
		}

		// 普通管理员只允许监控和查询。
		// 其余所有写操作、高危操作、卡密查看操作均限制为超级管理员。
		if strings.Contains(text, "查询") {
			session.SetStep("WAITING_QUERY_USER")
			telegram.ReplyText(bot, chatID, "🔍 请输入要查询的 **Telegram ID**、**带 @ 的 TG 用户名** 或 **ABS 用户名**：")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "监控") {
			telegram.ReplyText(bot, chatID, abs.DefaultClient.GetServerStats())
			storage.WriteAuditLog(userID, "VIEW_SERVER_STATS", "ABS", "管理员查看系统监控")
			return true
		}

		// 以下全部是超级管理员专属。
		if role != "super_admin" {
			telegram.ReplyText(bot, chatID, "❌ 权限不足：普通管理员只能使用【系统监控】和【查询用户】。")
			return true
		}

		if strings.Contains(text, "暂停") || strings.Contains(text, "封禁") {
			session.SetStep("WAITING_SUSPEND_USER")
			telegram.ReplyText(bot, chatID, "🛑 请输入要封禁/解封的用户 **Telegram ID**：\n系统会自动反转当前封禁状态。")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "删除用户") {
			session.SetStep("WAITING_FORCE_DELETE_USER")
			telegram.ReplyText(bot, chatID, "⚠️ **高危操作：物理删号**\n请输入要彻底抹除的用户 **Telegram ID**：")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "查码") {
			session.SetStep("WAITING_QUERY_CODE")
			telegram.ReplyText(bot, chatID, "🔍 请发送需要追溯的 **邀请码** 或 **续期卡密**：")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "模拟过期") {
			session.SetStep("WAITING_SIMULATE_EXPIRE")
			telegram.ReplyText(bot, chatID, "⏱️ 请输入要强制过期的用户 TG ID：")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "操控") {
			session.SetStep("WAITING_MANAGE_POINTS_ID")
			telegram.ReplyText(bot, chatID, "🎛️ 请输入需要人工调账的用户 **Telegram ID**：")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "生成") && strings.Contains(text, "邀请") {
			if replayPendingAdminCodes(bot, userID) {
				telegram.ClearSession(userID)
				return true
			}
			session.SetStep("WAITING_GEN_INVITE_COUNT")
			telegram.ReplyText(bot, chatID, "🔢 请输入生成【邀请码】的数量，建议一次不超过 100 张：")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "生成") && strings.Contains(text, "续期") {
			if replayPendingAdminCodes(bot, userID) {
				telegram.ClearSession(userID)
				return true
			}
			session.SetStep("WAITING_GEN_RENEW_DAYS")
			telegram.ReplyText(bot, chatID, "📅 请输入需要生成的续期卡天数，允许范围 1-365：")
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "邀请码价格") {
			price, err := storage.GetConfigIntChecked("invite_price", 300)
			if err != nil {
				log.Printf("⚠️ 邀请码价格配置读取失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 邀请码价格配置暂时读取失败，请稍后重试。")
				return true
			}
			session.SetStep("WAITING_SET_INVITE_PRICE")
			telegram.ReplyText(bot, chatID, fmt.Sprintf("🔢 当前售价为 `%d` 积分。请输入新的售卖积分：", price))
			telegram.UserSessions.Store(userID, session)
			return true
		}

		if strings.Contains(text, "续期卡价格") {
			price, err := storage.GetConfigIntChecked("renew_price", 150)
			if err != nil {
				log.Printf("⚠️ 续期卡价格配置读取失败: actor=%d err=%s", userID, textfmt.FormatPlainError(err))
				telegram.ReplyText(bot, chatID, "❌ 续期卡价格配置暂时读取失败，请稍后重试。")
				return true
			}
			session.SetStep("WAITING_SET_RENEW_PRICE")
			telegram.ReplyText(bot, chatID, fmt.Sprintf("🔢 当前售价为 `%d` 积分。请输入新的售卖积分：", price))
			telegram.UserSessions.Store(userID, session)
			return true
		}
	}

	if strings.Contains(text, "授权") || strings.Contains(text, "白名单") || (strings.Contains(text, "设置") && strings.Contains(text, "线路")) || strings.Contains(text, "备份") || strings.Contains(text, "后台状态") {
		if role != "super_admin" {
			telegram.ReplyText(bot, chatID, "❌ 此为超级管理员专属功能。")
			return true
		}
		if strings.Contains(text, "后台状态") {
			telegram.ReplyText(bot, chatID, formatBackgroundStatusReport())
			storage.WriteAuditLog(userID, "VIEW_BACKGROUND_STATUS", "background_jobs", "超级管理员查看后台任务状态")
			return true
		}
		if strings.Contains(text, "备份状态") {
			telegram.ReplyText(bot, chatID, formatBackupStatusReport())
			storage.WriteAuditLog(userID, "VIEW_BACKUP_STATUS", "database_backup", "超级管理员查看数据库备份状态")
			return true
		}
		if strings.Contains(text, "备份") {
			if config.AppConfig == nil || config.AppConfig.BackupGroupID == 0 {
				telegram.ReplyText(bot, chatID, "⚠️ 系统环境变量中尚未配置 `BACKUP_GROUP_ID`，无法发送。")
				return true
			}
			prepareBackupConfirmation(bot, chatID, userID, session)
			return true
		}
		if strings.Contains(text, "授权") {
			session.SetStep("WAITING_PROMOTE_ID")
			telegram.ReplyText(bot, chatID, "👤 请输入准备提拔的用户的 **Telegram ID**：")
			telegram.UserSessions.Store(userID, session)
			return true
		}
		if strings.Contains(text, "白名单") {
			session.SetStep("WAITING_WHITELIST_ID")
			telegram.ReplyText(bot, chatID, "🏳️ 请输入要免除保号惩罚的用户 **Telegram ID**：")
			telegram.UserSessions.Store(userID, session)
			return true
		}
		if strings.Contains(text, "设置") && strings.Contains(text, "线路") {
			session.SetStep("WAITING_SET_SERVER_LINES")
			telegram.ReplyText(bot, chatID, "🗺️ **请发送全新的服务器线路配置内容**：")
			telegram.UserSessions.Store(userID, session)
			return true
		}
	}

	if strings.Contains(text, "清理遗孀") {
		if role != "super_admin" {
			telegram.ReplyText(bot, chatID, "❌ 此为超级管理员专属高危功能。")
			return true
		}

		telegram.ReplyText(bot, chatID, "⏳ 正在拉取服务端数据进行全局对账，请稍候...")

		absUsers, err := abs.DefaultClient.GetAllUsers()
		if err != nil {
			telegram.ReplyText(bot, chatID, "❌ 无法连接到 ABS 服务端获取用户列表。")
			return true
		}

		var localUsers []model.User
		if err := storage.DB.Where("abs_user_id != ''").Find(&localUsers).Error; err != nil {
			telegram.ReplyText(bot, chatID, "❌ 本地数据库读取异常，为防止误删全服，对账协议已强行中止！")
			return true
		}

		localMap := make(map[string]bool)
		for _, lu := range localUsers {
			localMap[lu.AbsUserID] = true
		}

		var widowIDs []string
		var widowNames []string
		for _, au := range absUsers {
			if au.Type == "root" || au.Type == "admin" || au.ID == config.AppConfig.AbsTemplateID {
				continue
			}
			if !localMap[au.ID] {
				widowIDs = append(widowIDs, au.ID)
				widowNames = append(widowNames, au.Username)
			}
		}

		if len(widowIDs) == 0 {
			telegram.ReplyText(bot, chatID, "🎉 **全局对账完毕！**\n\nABS 服务端的所有常规账号均已完美绑定，不存在任何遗孀账号。")
			telegram.ClearSession(userID)
			return true
		}

		session.SetTemp("widow_ids", strings.Join(widowIDs, ","))
		session.SetStep("WAITING_CLEAN_WIDOWS_REASON")

		telegram.ReplyText(bot, chatID, fmt.Sprintf("⚠️ **警告：发现 %d 个未绑定 Bot 的遗孀账号**\n\n正在为您全量导出名单，请仔细核对：", len(widowIDs)))

		batchSize := 100
		for i := 0; i < len(widowNames); i += batchSize {
			end := i + batchSize
			if end > len(widowNames) {
				end = len(widowNames)
			}
			batch := widowNames[i:end]

			batchMsg := fmt.Sprintf("📦 **遗孀名单分组 (%d-%d)：**\n`%s`", i+1, end, strings.Join(batch, ", "))
			telegram.ReplyText(bot, chatID, batchMsg)

			time.Sleep(150 * time.Millisecond)
		}

		telegram.UserSessions.Store(userID, session)
	}

	return false
}
