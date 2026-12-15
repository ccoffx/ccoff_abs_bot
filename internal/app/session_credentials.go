package app

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"ccoff-abs-bot/internal/abs"
	"ccoff-abs-bot/internal/account"
	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/telegram"
	"ccoff-abs-bot/internal/textfmt"
)

func (r privateRequest) handleSafetyAuth() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		log.Printf("⚠️ 安全码验证读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重新输入安全码。")
		return
	}
	if ok, errMsg := storage.VerifyUserSecurityCodeWithCooldown(userID, text, u.SecurityCode); !ok {
		telegram.ReplyText(bot, chatID, errMsg)
		telegram.ClearSession(userID)
		return
	}
	session.SetStep("WAITING_NEW_PASSWORD")
	telegram.ReplyText(bot, chatID, "🔓 验证通过！**请输入新密码：**")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleNewPassword() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	if len(text) < 6 {
		telegram.ReplyText(bot, chatID, "❌ 密码太短：")
		return
	}
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		log.Printf("⚠️ 修改密码读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重新输入新密码。")
		return
	}
	if strings.TrimSpace(u.AbsUserID) == "" {
		log.Printf("⚠️ 修改密码缺少 ABS 用户ID: user=%d", userID)
		telegram.ReplyText(bot, chatID, "❌ 本地档案缺少 ABS 账号信息，请重新绑定后再试。")
		telegram.ClearSession(userID)
		return
	}
	telegram.ReplyText(bot, chatID, "⏳ 正在同步密码...")
	go func() {
		if err := abs.DefaultClient.UpdateAbsPassword(u.AbsUserID, text); err != nil {
			telegram.ReplyText(bot, chatID, "❌ 服务端密码更改失败: "+textfmt.FormatMarkdownError(err))
			return
		}
		telegram.ReplyText(bot, chatID, "✅ **服务端密码已修改！**")
	}()
	telegram.ClearSession(userID)
}

func (r privateRequest) handleUsernameAuth() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		log.Printf("⚠️ 修改用户名安全码校验读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重新输入安全码。")
		telegram.ClearSession(userID)
		return
	}
	if ok, errMsg := storage.VerifyUserSecurityCodeWithCooldown(userID, text, u.SecurityCode); !ok {
		telegram.ReplyText(bot, chatID, errMsg)
		telegram.ClearSession(userID)
		return
	}
	session.SetStep("WAITING_USERNAME_PASSWORD")
	telegram.ReplyText(bot, chatID, "🔓 安全码验证通过！\n\n🔑 **请输入您当前的登录密码以进一步验证身份：**")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleUsernamePassword() {
	bot := r.bot
	session := r.session
	userID := r.userID
	chatID := r.chatID
	text := r.text
	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		log.Printf("⚠️ 修改用户名密码校验读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重试。")
		telegram.ClearSession(userID)
		return
	}
	if strings.TrimSpace(u.AbsUserID) == "" {
		telegram.ReplyText(bot, chatID, "❌ 本地档案缺少 ABS 账号信息，请重新绑定后再试。")
		telegram.ClearSession(userID)
		return
	}
	// ABS 密码是外部服务凭据，验证失败必须持久化限速，防止通过 Bot 无限爆破。
	if locked, lockMessage := storage.AbsPasswordLockedMessage(userID); locked {
		telegram.ReplyText(bot, chatID, lockMessage)
		telegram.ClearSession(userID)
		return
	}
	telegram.ReplyText(bot, chatID, "⏳ 正在校验密码...")
	if _, err := abs.DefaultClient.VerifyUser(u.Username, text); err != nil {
		log.Printf("⚠️ 修改用户名密码校验失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 密码错误，身份校验未通过。修改用户名已取消。\n\n"+storage.RecordABSPasswordFailure(userID))
		telegram.ClearSession(userID)
		return
	}
	storage.ResetABSPasswordFailures(userID)
	session.SetStep("WAITING_NEW_USERNAME")
	telegram.ReplyText(bot, chatID, "✅ 密码验证通过！\n\n📝 **请输入新的用户名**\n(⚠️ 仅限 3-20 位字母、数字、下划线)")
	telegram.UserSessions.Store(userID, session)
}

func (r privateRequest) handleNewUsername() {
	bot := r.bot
	userID := r.userID
	chatID := r.chatID
	text := r.text
	newUsername := strings.TrimSpace(text)
	if valid, _ := regexp.MatchString(`^[a-zA-Z0-9_]{3,20}$`, newUsername); !valid {
		telegram.ReplyText(bot, chatID, "❌ 用户名格式不合规！只允许 3-20 位的字母、数字或下划线，请重新输入：")
		return
	}

	var u model.User
	if err := storage.DB.Where("telegram_id = ?", userID).First(&u).Error; err != nil {
		log.Printf("⚠️ 修改用户名读取本地档案失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 本地档案读取失败，请稍后重新输入新用户名。")
		return
	}
	if strings.TrimSpace(u.AbsUserID) == "" {
		telegram.ReplyText(bot, chatID, "❌ 本地档案缺少 ABS 账号信息，请重新绑定后再试。")
		telegram.ClearSession(userID)
		return
	}
	oldUsername := u.Username
	if newUsername == oldUsername {
		telegram.ReplyText(bot, chatID, "⚠️ 新用户名与当前用户名相同，请输入一个不同的用户名：")
		return
	}

	// 改名前先做一次本地占用预检，便于快速失败、避免无谓的 ABS 调用。
	var conflictCount int64
	if err := storage.DB.Model(&model.User{}).
		Where("username = ? AND telegram_id <> ?", newUsername, userID).
		Count(&conflictCount).Error; err != nil {
		log.Printf("⚠️ 修改用户名占用预检失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 用户名校验失败，请稍后重试。")
		return
	}
	if conflictCount > 0 {
		telegram.ReplyText(bot, chatID, "❌ 该用户名已被占用，请换一个再试：")
		return
	}

	telegram.ReplyText(bot, chatID, "⏳ 正在同步用户名到服务端...")

	if err := abs.DefaultClient.UpdateAbsUsername(u.AbsUserID, newUsername); err != nil {
		log.Printf("⚠️ 修改用户名服务端写入失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		telegram.ReplyText(bot, chatID, "❌ 服务端用户名修改失败: "+textfmt.FormatMarkdownError(err))
		telegram.ClearSession(userID)
		return
	}

	if err := account.RenameLocalUsernameWithAudit(userID, oldUsername, newUsername, u.AbsUserID); err != nil {
		// 本地写入失败：尝试把 ABS 用户名回滚到旧值，避免本地与服务端不一致。
		rollbackErr := abs.DefaultClient.UpdateAbsUsername(u.AbsUserID, oldUsername)
		if rollbackErr != nil {
			log.Printf("❌ 修改用户名本地写入失败且 ABS 回滚失败: user=%d new=%s err=%s rollback_err=%s",
				userID, textfmt.FormatPlainValue(newUsername), textfmt.FormatPlainError(err), textfmt.FormatPlainError(rollbackErr))
			telegram.ReplyText(bot, chatID, fmt.Sprintf(
				"❌ **修改中止！**\n\nABS 已改名，但本地档案写入失败：%s\n\n⚠️ 系统尝试回滚 ABS 用户名也失败：%s\n请立刻联系管理员处理。",
				textfmt.FormatMarkdownError(err),
				textfmt.FormatMarkdownError(rollbackErr),
			))
			telegram.ClearSession(userID)
			return
		}

		if errors.Is(err, storage.ErrUsernameTaken) {
			telegram.ReplyText(bot, chatID, "❌ 该用户名刚刚已被他人抢先占用，本次修改已回滚，请换一个再试。")
		} else if errors.Is(err, storage.ErrUsernameUnchanged) {
			telegram.ReplyText(bot, chatID, "⚠️ 新用户名与当前用户名相同，本次未做修改。")
		} else {
			log.Printf("⚠️ 修改用户名本地写入失败（ABS 已回滚）: user=%d err=%s", userID, textfmt.FormatPlainError(err))
			telegram.ReplyText(bot, chatID, "❌ 本地档案写入失败，本次修改已回滚，请稍后重试。")
		}
		telegram.ClearSession(userID)
		return
	}

	telegram.ReplyText(bot, chatID, fmt.Sprintf("✅ **用户名修改成功！**\n\n新用户名：`%s`\n下次登录有声书请使用新用户名。", textfmt.EscapeMarkdown(newUsername)))
	telegram.ClearSession(userID)

}
