package game

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func gardenInventoryByNamesWithError(userID int64, names []string) (map[string]int, error) {
	result := make(map[string]int)
	if len(names) == 0 {
		return result, nil
	}
	var items []model.Inventory
	if err := storage.DB.Where("user_id = ? AND item_name IN ? AND quantity > 0", userID, names).Find(&items).Error; err != nil {
		return result, err
	}
	for _, item := range items {
		result[item.ItemName] = item.Quantity
	}
	return result, nil
}

func gardenInventoryTotalWithError(userID int64, names []string) (int, error) {
	total := 0
	items, err := gardenInventoryByNamesWithError(userID, names)
	if err != nil {
		return 0, err
	}
	for _, qty := range items {
		total += qty
	}
	return total, nil
}

func gardenTodaySeedPurchasesWithError(userID int64, dayKey string) (map[string]int, error) {
	var rows []model.GardenSeedPurchase
	if err := storage.DB.Where("user_id = ? AND day_key = ?", userID, dayKey).Find(&rows).Error; err != nil {
		return map[string]int{}, err
	}
	result := make(map[string]int, len(rows))
	for _, row := range rows {
		result[row.SeedKey] = row.Quantity
	}
	return result, nil
}

func gardenTodayHerbMarketSalesWithError(userID int64, dayKey string) (map[string]int, error) {
	var rows []model.GardenHerbMarketSale
	if err := storage.DB.Where("user_id = ? AND day_key = ?", userID, dayKey).Find(&rows).Error; err != nil {
		return map[string]int{}, err
	}
	result := make(map[string]int, len(rows))
	for _, row := range rows {
		result[row.SeedKey] = row.Quantity
	}
	return result, nil
}

func gardenUnlockedRecipesWithError(userID int64) (map[string]bool, error) {
	var rows []model.GardenRecipeUnlock
	if err := storage.DB.Where("user_id = ?", userID).Find(&rows).Error; err != nil {
		return map[string]bool{}, err
	}
	result := make(map[string]bool, len(rows))
	for _, row := range rows {
		result[row.RecipeKey] = true
	}
	return result, nil
}

func gardenSeedItemNames() []string {
	names := make([]string, 0, len(GardenSeeds))
	for _, cfg := range GardenSeeds {
		names = append(names, cfg.SeedName)
	}
	sort.Strings(names)
	return names
}

func gardenHerbItemNames() []string {
	names := make([]string, 0, len(GardenSeeds))
	for _, cfg := range GardenSeeds {
		names = append(names, cfg.HerbName)
	}
	sort.Strings(names)
	return names
}

func gardenPillItemNames() []string {
	names := make([]string, 0, len(GardenRecipes))
	for _, cfg := range GardenRecipes {
		names = append(names, cfg.ProductName)
	}
	sort.Strings(names)
	return names
}

func gardenDurationText(d time.Duration) string {
	if d <= 0 {
		return "已成熟"
	}
	d = d.Round(time.Minute)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h > 0 {
		return fmt.Sprintf("%d小时%d分", h, m)
	}
	return fmt.Sprintf("%d分", m)
}

func gardenYieldText(cfg gardenSeedConfig) string {
	if cfg.YieldMin <= 0 || cfg.YieldMax <= 0 {
		return "未知"
	}
	if cfg.YieldMin == cfg.YieldMax {
		return fmt.Sprintf("%d株", cfg.YieldMin)
	}
	return fmt.Sprintf("%d-%d株", cfg.YieldMin, cfg.YieldMax)
}

func gardenErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrPointsNotEnough):
		return "POINTS_NOT_ENOUGH"
	case errors.Is(err, storage.ErrUserNotFound):
		return "USER_NOT_FOUND"
	case errors.Is(err, storage.ErrGardenPlotMax):
		return "GARDEN_PLOT_MAX"
	case errors.Is(err, storage.ErrGardenDailyLimit):
		return "GARDEN_DAILY_LIMIT"
	case errors.Is(err, storage.ErrGardenSeedNotAvailable):
		return "GARDEN_SEED_NOT_AVAILABLE"
	case errors.Is(err, storage.ErrGardenSeedUnknown):
		return "GARDEN_SEED_UNKNOWN"
	case errors.Is(err, storage.ErrGardenPlotNotFound):
		return "GARDEN_PLOT_NOT_FOUND"
	case errors.Is(err, storage.ErrGardenPlotBusy):
		return "GARDEN_PLOT_BUSY"
	case errors.Is(err, storage.ErrGardenNoEmptyPlot):
		return "GARDEN_NO_EMPTY_PLOT"
	case errors.Is(err, storage.ErrGardenSeedNotEnough):
		return "GARDEN_SEED_NOT_ENOUGH"
	case errors.Is(err, storage.ErrGardenAlreadyHarvested):
		return "GARDEN_ALREADY_HARVESTED"
	case errors.Is(err, storage.ErrGardenNoMaturePlant):
		return "GARDEN_NO_MATURE_PLANT"
	case errors.Is(err, storage.ErrGardenHerbNotSellable):
		return "GARDEN_HERB_NOT_SELLABLE"
	case errors.Is(err, storage.ErrGardenHerbNotEnough):
		return "GARDEN_HERB_NOT_ENOUGH"
	case errors.Is(err, storage.ErrGardenHerbQuantityInvalid):
		return "GARDEN_HERB_QUANTITY_INVALID"
	case errors.Is(err, storage.ErrGardenRecipeUnknown):
		return "GARDEN_RECIPE_UNKNOWN"
	case errors.Is(err, storage.ErrGardenRecipeUnlocked):
		return "GARDEN_RECIPE_UNLOCKED"
	case errors.Is(err, storage.ErrGardenRecipeLocked):
		return "GARDEN_RECIPE_LOCKED"
	case errors.Is(err, storage.ErrGardenMaterialNotEnough):
		return "GARDEN_MATERIAL_NOT_ENOUGH"
	case err != nil:
		return storage.FallbackBusinessErrorCode(err)
	default:
		return ""
	}
}

func GardenActionErrorText(err error) string {
	if err == nil {
		return ""
	}
	if storage.IsUniqueConstraintError(err) {
		return "操作过于频繁，请刷新药园后重试"
	}
	switch gardenErrorCode(err) {
	case "POINTS_NOT_ENOUGH":
		return "积分不足"
	case "USER_NOT_FOUND":
		return "未找到积分账户"
	case "GARDEN_PLOT_MAX":
		return "灵田已达上限"
	case "GARDEN_DAILY_LIMIT":
		return "今日种子限购已满"
	case "GARDEN_SEED_NOT_AVAILABLE":
		return "该种子暂不售卖"
	case "GARDEN_SEED_UNKNOWN":
		return "种子配置不存在"
	case "GARDEN_PLOT_NOT_FOUND":
		return "灵田不存在"
	case "GARDEN_PLOT_BUSY":
		return "这块灵田已有药草"
	case "GARDEN_NO_EMPTY_PLOT":
		return "暂无空闲灵田"
	case "GARDEN_SEED_NOT_ENOUGH":
		return "种子不足"
	case "GARDEN_ALREADY_HARVESTED":
		return "药草已被收获"
	case "GARDEN_NO_MATURE_PLANT":
		return "暂无成熟药草"
	case "GARDEN_HERB_NOT_SELLABLE":
		return "该药草暂不可回收"
	case "GARDEN_HERB_NOT_ENOUGH":
		return "药草不足"
	case "GARDEN_HERB_QUANTITY_INVALID":
		return "回收数量异常"
	case "GARDEN_RECIPE_UNKNOWN":
		return "丹方不存在"
	case "GARDEN_RECIPE_UNLOCKED":
		return "丹方已学会"
	case "GARDEN_RECIPE_LOCKED":
		return "尚未参悟丹方"
	case "GARDEN_MATERIAL_NOT_ENOUGH":
		return "炼丹材料不足"
	default:
		log.Printf("⚠️ 药园操作失败: %s", textfmt.FormatPlainError(err))
		return "操作失败，请稍后再试"
	}
}
