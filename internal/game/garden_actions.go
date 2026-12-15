package game

import (
	"fmt"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func ensureGardenAccessible(userID int64) (bool, string) {
	var plotCount int64
	if err := storage.DB.Model(&model.GardenPlot{}).Where("user_id = ?", userID).Count(&plotCount).Error; err != nil {
		log.Printf("⚠️ 读取药园灵田失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		return false, "❌ 药园灵脉紊乱，请稍后再试。"
	}
	if plotCount > 0 {
		return true, ""
	}

	cul := GetOrCreateCultivation(userID)
	if cul == nil {
		return false, "❌ 斗气档案读取失败，请稍后再试。"
	}
	if cul.MajorRealm < gardenUnlockMajor {
		return false, fmt.Sprintf("🌱 **【药园尚未开启】**\n\n当前境界：%s\n药园需达到 **斗者境界** 后开启。", GetRealmName(cul))
	}

	if err := createGardenInitialPlotIfMissing(userID); err != nil {
		log.Printf("⚠️ 初始化药园失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
		return false, "❌ 药园开辟失败，请稍后再试。"
	}
	return true, ""
}

func renderGardenHome(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	var plotCount int64
	var readyCount int64
	plotErr := storage.DB.Model(&model.GardenPlot{}).Where("user_id = ?", userID).Count(&plotCount).Error
	readyErr := storage.DB.Model(&model.GardenPlanting{}).
		Where("user_id = ? AND status = ? AND matures_at <= ?", userID, gardenStatusGrowing, time.Now()).
		Count(&readyCount).Error

	seedTotal, seedErr := gardenInventoryTotalWithError(userID, gardenSeedItemNames())
	herbTotal, herbErr := gardenInventoryTotalWithError(userID, gardenHerbItemNames())
	var recipeCount int64
	recipeErr := storage.DB.Model(&model.GardenRecipeUnlock{}).Where("user_id = ?", userID).Count(&recipeCount).Error
	if plotErr != nil {
		log.Printf("⚠️ 读取药园灵田数量失败: user=%d err=%s", userID, textfmt.FormatPlainError(plotErr))
	}
	if readyErr != nil {
		log.Printf("⚠️ 读取药园成熟数量失败: user=%d err=%s", userID, textfmt.FormatPlainError(readyErr))
	}
	if seedErr != nil {
		log.Printf("⚠️ 读取药园种子数量失败: user=%d err=%s", userID, textfmt.FormatPlainError(seedErr))
	}
	if herbErr != nil {
		log.Printf("⚠️ 读取药园药草数量失败: user=%d err=%s", userID, textfmt.FormatPlainError(herbErr))
	}
	if recipeErr != nil {
		log.Printf("⚠️ 读取药园丹方数量失败: user=%d err=%s", userID, textfmt.FormatPlainError(recipeErr))
	}

	text := fmt.Sprintf("🌱 **【药园】**\n\n灵田：`%s/%d` 块\n成熟：`%s` 块\n种子：`%s` 枚\n药草：`%s` 株\n已学丹方：`%s` 张",
		GardenCountText(plotCount, plotErr == nil),
		gardenMaxPlots,
		GardenCountText(readyCount, readyErr == nil),
		GardenCountText(int64(seedTotal), seedErr == nil),
		GardenCountText(int64(herbTotal), herbErr == nil),
		GardenCountText(recipeCount, recipeErr == nil))
	text += "\n\n" + gardenProgressText(userID)
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("灵田管理", "garden:fields"),
			tgbotapi.NewInlineKeyboardButtonData("种子商店", "garden:shop"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("草药背包", "garden:herbs"),
			tgbotapi.NewInlineKeyboardButtonData("药铺回收", "garden:market"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("丹方炼丹", "garden:recipes"),
			tgbotapi.NewInlineKeyboardButtonData("等级说明", "garden:level"),
		),
	)
	return text, markup
}

func GardenCountText(count int64, available bool) string {
	if !available {
		return "读取失败"
	}
	return fmt.Sprintf("%d", count)
}

func renderGardenFields(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	plots, plotErr := gardenUserPlotsWithError(userID)
	if plotErr != nil {
		log.Printf("⚠️ 读取灵田列表失败: user=%d err=%s", userID, textfmt.FormatPlainError(plotErr))
	}
	active, plantingErr := gardenActivePlantingsByPlotWithError(userID)
	if plantingErr != nil {
		log.Printf("⚠️ 读取种植记录失败: user=%d err=%s", userID, textfmt.FormatPlainError(plantingErr))
	}
	now := time.Now()

	var readyCount int
	var b strings.Builder
	b.WriteString("🌾 **【灵田管理】**\n\n")
	if plotErr != nil || plantingErr != nil {
		b.WriteString("灵田状态读取失败，请稍后再试。\n")
	} else if len(plots) == 0 {
		b.WriteString("尚未开辟灵田。\n")
	} else {
		for _, plot := range plots {
			if planting, ok := active[plot.ID]; ok {
				if !planting.MaturesAt.After(now) {
					readyCount++
					b.WriteString(fmt.Sprintf("`%d` 号灵田：%s，**已成熟**\n", plot.PlotNo, textfmt.InventoryItemMarkdownName(planting.HerbName)))
				} else {
					b.WriteString(fmt.Sprintf("`%d` 号灵田：%s，剩余 `%s`\n", plot.PlotNo, textfmt.InventoryItemMarkdownName(planting.HerbName), gardenDurationText(time.Until(planting.MaturesAt))))
				}
			} else {
				b.WriteString(fmt.Sprintf("`%d` 号灵田：空闲\n", plot.PlotNo))
			}
		}
	}

	rows := make([][]tgbotapi.InlineKeyboardButton, 0)
	if plotErr == nil && plantingErr == nil {
		for _, plot := range plots {
			if _, ok := active[plot.ID]; ok {
				continue
			}
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("种植 %d 号田", plot.PlotNo), fmt.Sprintf("garden:plantlist:%d", plot.PlotNo)),
			))
		}

		if readyCount > 0 {
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("🌾 一键收获 · %d 块", readyCount), "garden:harvestall"),
			))
		}
		if len(plots) > len(active) {
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🌱 一键种植", "garden:plantalllist"),
			))
		}
		if len(plots) < gardenMaxPlots {
			nextNo := len(plots) + 1
			cost := gardenPlotCosts[nextNo]
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("开垦第 %d 块田 · %d 积分", nextNo, cost), fmt.Sprintf("garden:open:%d:%d", nextNo, cost)),
			))
		}
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("刷新灵田", "garden:fields"),
		tgbotapi.NewInlineKeyboardButtonData("返回药园", "garden:home"),
	))
	return b.String(), tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func renderGardenPlantList(userID int64, plotNo int) (string, tgbotapi.InlineKeyboardMarkup) {
	experience, progressErr := gardenExperience(storage.DB, userID)
	inv, invErr := gardenInventoryByNamesWithError(userID, gardenSeedItemNames())
	if invErr != nil {
		log.Printf("⚠️ 读取药园种子库存失败: user=%d err=%s", userID, textfmt.FormatPlainError(invErr))
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("🌱 **【选择种子】**\n\n目标灵田：`%d` 号\n\n", plotNo))

	rows := make([][]tgbotapi.InlineKeyboardButton, 0)
	if invErr != nil {
		b.WriteString("种子库存读取失败，请稍后再试。\n")
	} else {
		for _, cfg := range GardenSeeds {
			qty := inv[cfg.SeedName]
			if qty <= 0 {
				continue
			}
			b.WriteString(fmt.Sprintf("%s：`%d` 枚，成熟 `%s`，产量 `%s`\n", textfmt.InventoryItemMarkdownName(cfg.SeedName), qty, gardenDurationPreview(cfg, experience, progressErr), gardenYieldText(cfg)))
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("种 %s", cfg.HerbName), fmt.Sprintf("garden:plant:%d:%s", plotNo, cfg.Key)),
			))
		}
		if len(rows) == 0 {
			b.WriteString("乾坤袋中暂无种子，请先去种子商店购买。\n")
		}
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("种子商店", "garden:shop"),
		tgbotapi.NewInlineKeyboardButtonData("返回灵田", "garden:fields"),
	))
	return b.String(), tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func renderGardenSeedShop(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	experience, progressErr := gardenExperience(storage.DB, userID)
	dayKey := storage.SignInDateKey(time.Now())
	purchases, purchaseErr := gardenTodaySeedPurchasesWithError(userID, dayKey)
	if purchaseErr != nil {
		log.Printf("⚠️ 读取种子限购记录失败: user=%d day=%s err=%s", userID, textfmt.FormatPlainValue(dayKey), textfmt.FormatPlainError(purchaseErr))
	}
	inv, invErr := gardenInventoryByNamesWithError(userID, gardenSeedItemNames())
	if invErr != nil {
		log.Printf("⚠️ 读取种子商店库存失败: user=%d err=%s", userID, textfmt.FormatPlainError(invErr))
	}
	points := 0
	pointsAvailable := true
	var u model.User
	if err := storage.DB.Select("points").Where("telegram_id = ?", userID).First(&u).Error; err == nil {
		points = u.Points
	} else {
		pointsAvailable = false
		log.Printf("⚠️ 种子商店钱包读取失败: user=%d err=%s", userID, textfmt.FormatPlainError(err))
	}
	pointsText := GardenCountText(int64(points), pointsAvailable)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("🛒 **【种子商店】**\n\n账户可用积分：`%s`\n每日限购按北京时间刷新。\n\n", pointsText))

	rows := make([][]tgbotapi.InlineKeyboardButton, 0)
	for _, cfg := range GardenSeeds {
		if !cfg.Purchasable {
			continue
		}
		leftText := "读取失败"
		left := 0
		if purchaseErr == nil {
			bought := purchases[cfg.Key]
			left = cfg.DailyLimit - bought
			if left < 0 {
				left = 0
			}
			leftText = fmt.Sprintf("%d/%d", left, cfg.DailyLimit)
		}
		heldText := GardenCountText(int64(inv[cfg.SeedName]), invErr == nil)
		b.WriteString(fmt.Sprintf("%s：`%d` 积分，产量 `%s`，成熟 `%s`，今日剩余 `%s`，持有 `%s`\n",
			textfmt.InventoryItemMarkdownName(cfg.SeedName), cfg.Price, gardenYieldText(cfg), gardenDurationPreview(cfg, experience, progressErr), leftText, heldText))
		switch {
		case purchaseErr != nil || !pointsAvailable:
		case left <= 0:
			b.WriteString("  今日额度已用完\n")
		case points < cfg.Price:
			fmt.Fprintf(&b, "  还差 `%d` 积分\n", cfg.Price-points)
		default:
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("买 %s · %d 积分", cfg.HerbName, cfg.Price), fmt.Sprintf("garden:buy:%s", cfg.Key)),
			))
		}
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🌱 去种植", "garden:plantalllist"),
		tgbotapi.NewInlineKeyboardButtonData("灵田管理", "garden:fields"),
	))
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("刷新商店", "garden:shop"),
		tgbotapi.NewInlineKeyboardButtonData("返回药园", "garden:home"),
	))
	return b.String(), tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func renderGardenHerbs(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	inv, invErr := gardenInventoryByNamesWithError(userID, gardenHerbItemNames())
	if invErr != nil {
		log.Printf("⚠️ 读取草药背包失败: user=%d err=%s", userID, textfmt.FormatPlainError(invErr))
	}

	var b strings.Builder
	b.WriteString("🌿 **【草药背包】**\n\n")
	hasHerb := false
	if invErr != nil {
		b.WriteString("草药库存读取失败，请稍后再试。\n")
	} else {
		for _, cfg := range GardenSeeds {
			qty := inv[cfg.HerbName]
			if qty <= 0 {
				continue
			}
			hasHerb = true
			b.WriteString(fmt.Sprintf("%s：`%d` 株\n", textfmt.InventoryItemMarkdownName(cfg.HerbName), qty))
		}
		if !hasHerb {
			b.WriteString("暂未收获药草。\n")
		}
	}

	rows := [][]tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("药铺回收", "garden:market"),
			tgbotapi.NewInlineKeyboardButtonData("丹方炼丹", "garden:recipes"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("返回药园", "garden:home"),
		),
	}
	return b.String(), tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func renderGardenHerbMarket(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	inv, invErr := gardenInventoryByNamesWithError(userID, gardenHerbItemNames())
	if invErr != nil {
		log.Printf("⚠️ 读取药铺回收库存失败: user=%d err=%s", userID, textfmt.FormatPlainError(invErr))
	}
	now := time.Now()
	dayKey := gardenHerbMarketDayKey(now)
	offers := gardenTodayHerbMarketOffers(now)
	offerBySeed := gardenTodayHerbMarketOfferMap(now)
	marketSales, marketSalesErr := gardenTodayHerbMarketSalesWithError(userID, dayKey)
	if marketSalesErr != nil {
		log.Printf("⚠️ 读取药市急收额度失败: user=%d day=%s err=%s", userID, textfmt.FormatPlainValue(dayKey), textfmt.FormatPlainError(marketSalesErr))
	}

	var b strings.Builder
	b.WriteString("🏪 **【药铺回收】**\n\n药草可兑换积分；超出急收额度的部分按基础价结算。\n急收额度于北京时间每日 22:00 刷新。\n")
	var wallet model.User
	if err := storage.DB.Select("points").Where("telegram_id = ?", userID).Take(&wallet).Error; err == nil {
		fmt.Fprintf(&b, "当前积分：`%d`\n", wallet.Points)
	}
	b.WriteString("\n")
	if len(offers) > 0 {
		b.WriteString("今日药市急收：\n")
		for _, offer := range offers {
			leftText := "读取失败"
			if marketSalesErr == nil {
				left := offer.Limit - marketSales[offer.SeedKey]
				if left < 0 {
					left = 0
				}
				leftText = fmt.Sprintf("%d/%d", left, offer.Limit)
			}
			b.WriteString(fmt.Sprintf("- %s：`%d` 积分/株，剩余 `%s`\n", textfmt.InventoryItemMarkdownName(offer.HerbName), offer.Price, leftText))
		}
	}
	b.WriteString("\n")

	rows := make([][]tgbotapi.InlineKeyboardButton, 0)
	hasHerbs := false
	if invErr != nil {
		b.WriteString("药草库存读取失败，请稍后再试。\n")
	} else {
		for _, cfg := range GardenSeeds {
			qty := inv[cfg.HerbName]
			if qty <= 0 {
				continue
			}
			hasHerbs = true
			basePrice := GardenHerbBaseSellPrice(cfg)
			line := fmt.Sprintf("%s：`%d` 株，基础回收 `%d` 积分/株", textfmt.InventoryItemMarkdownName(cfg.HerbName), qty, basePrice)
			if offer, ok := offerBySeed[cfg.Key]; ok && offer.Price > basePrice {
				leftText := "读取失败"
				if marketSalesErr == nil {
					left := offer.Limit - marketSales[offer.SeedKey]
					if left < 0 {
						left = 0
					}
					leftText = fmt.Sprintf("%d", left)
				}
				line += fmt.Sprintf("，急收 `%d` 积分/株（剩 `%s`）", offer.Price, leftText)
			}
			b.WriteString(line + "\n")
			if marketSalesErr == nil {
				rows = append(rows, tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("回收 %s · 持有 %d 株", cfg.HerbName, qty), "garden:sellqty:"+cfg.Key),
				))
			}
		}
		if !hasHerbs {
			b.WriteString("暂未收获可回收药草。\n")
		} else if marketSalesErr != nil {
			b.WriteString("急收额度暂不可用，请稍后重新进入药铺。\n")
		}
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("种子商店", "garden:shop"),
		tgbotapi.NewInlineKeyboardButtonData("返回灵田", "garden:fields"),
	), tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("草药背包", "garden:herbs"),
		tgbotapi.NewInlineKeyboardButtonData("返回药园", "garden:home"),
	))
	return b.String(), tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func renderGardenRecipes(userID int64) (string, tgbotapi.InlineKeyboardMarkup) {
	unlocked, unlockedErr := gardenUnlockedRecipesWithError(userID)
	if unlockedErr != nil {
		log.Printf("⚠️ 读取丹方解锁记录失败: user=%d err=%s", userID, textfmt.FormatPlainError(unlockedErr))
	}
	inv, invErr := gardenInventoryByNamesWithError(userID, append(gardenHerbItemNames(), gardenPillItemNames()...))
	if invErr != nil {
		log.Printf("⚠️ 读取丹方炼丹库存失败: user=%d err=%s", userID, textfmt.FormatPlainError(invErr))
	}
	var wallet model.User
	walletErr := storage.DB.Select("points").Where("telegram_id = ?", userID).Take(&wallet).Error
	if walletErr != nil {
		log.Printf("⚠️ 读取炼丹钱包失败: user=%d err=%s", userID, textfmt.FormatPlainError(walletErr))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🧪 **【丹方炼丹】**\n\n当前积分：`%s`\n丹方永久解锁，炼丹当前为必成。\n\n", GardenCountText(int64(wallet.Points), walletErr == nil))
	if unlockedErr != nil {
		b.WriteString("丹方解锁状态读取失败，请稍后再试。\n\n")
	}
	if invErr != nil {
		b.WriteString("炼丹材料库存读取失败，请稍后再试。\n\n")
	}

	rows := make([][]tgbotapi.InlineKeyboardButton, 0)
	for _, cfg := range GardenRecipes {
		state := "未学"
		if unlockedErr != nil {
			state = "读取失败"
		} else if unlocked[cfg.Key] {
			state = "已学"
		}
		b.WriteString(fmt.Sprintf("**%s** -> %s（%s）\n", textfmt.EscapeMarkdown(cfg.Name), textfmt.InventoryItemMarkdownName(cfg.ProductName), state))
		if effectLine := PillEffectMarkdownLine(cfg.ProductName); effectLine != "" {
			b.WriteString(effectLine + "\n")
		}
		productCountText := GardenCountText(int64(inv[cfg.ProductName]), invErr == nil)
		b.WriteString(fmt.Sprintf("解锁 `%d` 积分，炼丹 `%d` 积分，持有成丹 `%s`\n", cfg.UnlockPrice, cfg.AlchemyCost, productCountText))
		b.WriteString("材料：")
		var missing []string
		for i, mat := range cfg.Materials {
			if i > 0 {
				b.WriteString("，")
			}
			matCountText := GardenCountText(int64(inv[mat.ItemName]), invErr == nil)
			b.WriteString(fmt.Sprintf("%s x%d（有%s）", textfmt.InventoryItemMarkdownName(mat.ItemName), mat.Quantity, matCountText))
			if deficit := mat.Quantity - inv[mat.ItemName]; invErr == nil && deficit > 0 {
				missing = append(missing, fmt.Sprintf("%s ×%d", textfmt.InventoryItemMarkdownName(mat.ItemName), deficit))
			}
		}
		b.WriteString("\n")

		if unlockedErr != nil || walletErr != nil {
			b.WriteString("\n")
			continue
		}
		if !unlocked[cfg.Key] {
			if deficit := cfg.UnlockPrice - wallet.Points; deficit > 0 {
				fmt.Fprintf(&b, "参悟还差 `%d` 积分。\n", deficit)
			} else {
				rows = append(rows, tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("参悟 %s · %d 积分", cfg.Name, cfg.UnlockPrice), "garden:recipebuy:"+cfg.Key),
				))
			}
		} else if invErr == nil {
			if deficit := cfg.AlchemyCost - wallet.Points; deficit > 0 {
				missing = append(missing, fmt.Sprintf("`%d` 积分", deficit))
			}
			if len(missing) > 0 {
				fmt.Fprintf(&b, "炼制还缺：%s。\n", strings.Join(missing, "、"))
			} else {
				rows = append(rows, tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("炼制 %s · %d 积分", cfg.ProductName, cfg.AlchemyCost), "garden:alchemy:"+cfg.Key),
				))
			}
		}
		b.WriteString("\n")
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("刷新丹方", "garden:recipes"),
		tgbotapi.NewInlineKeyboardButtonData("返回灵田", "garden:fields"),
	), tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("返回药园", "garden:home"),
	))
	return b.String(), tgbotapi.NewInlineKeyboardMarkup(rows...)
}
