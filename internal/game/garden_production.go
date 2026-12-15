package game

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
	"ccoff-abs-bot/internal/textfmt"
)

func createGardenInitialPlotIfMissing(userID int64) error {
	if userID == 0 {
		return fmt.Errorf("GARDEN_INITIAL_PLOT_INVALID")
	}
	plot := model.GardenPlot{
		UserID:     userID,
		PlotNo:     1,
		UnlockedAt: time.Now(),
	}
	res := storage.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&plot)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	return nil
}

func createGardenPlotInTx(tx *gorm.DB, plot *model.GardenPlot) error {
	if tx == nil || plot == nil {
		return fmt.Errorf("GARDEN_PLOT_INVALID")
	}
	entry := *plot
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrGardenPlotMax
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("GARDEN_PLOT_CREATE_MISSED")
	}
	*plot = entry
	return nil
}

func createGardenPlantingInTx(tx *gorm.DB, planting *model.GardenPlanting) error {
	if tx == nil || planting == nil {
		return fmt.Errorf("GARDEN_PLANTING_INVALID")
	}
	entry := *planting
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrGardenPlotBusy
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("GARDEN_PLANTING_CREATE_MISSED")
	}
	*planting = entry
	return nil
}

func createGardenRecipeUnlockInTx(tx *gorm.DB, unlock *model.GardenRecipeUnlock) error {
	if tx == nil || unlock == nil {
		return fmt.Errorf("GARDEN_RECIPE_UNLOCK_INVALID")
	}
	entry := *unlock
	res := tx.Create(&entry)
	if res.Error != nil {
		if storage.IsUniqueConstraintError(res.Error) {
			return storage.ErrGardenRecipeUnlocked
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("GARDEN_RECIPE_UNLOCK_CREATE_MISSED")
	}
	*unlock = entry
	return nil
}

func createGardenSeedPurchaseIfMissingInTx(tx *gorm.DB, purchase *model.GardenSeedPurchase) error {
	if tx == nil || purchase == nil {
		return fmt.Errorf("GARDEN_SEED_PURCHASE_INVALID")
	}
	entry := *purchase
	entry.SeedKey = textfmt.FormatPlainValue(entry.SeedKey)
	entry.DayKey = textfmt.FormatPlainValue(entry.DayKey)
	if entry.UserID == 0 || entry.SeedKey == "" || entry.DayKey == "" {
		return fmt.Errorf("GARDEN_SEED_PURCHASE_INVALID")
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	*purchase = entry
	return nil
}

func createGardenHerbMarketSaleIfMissingInTx(tx *gorm.DB, sale *model.GardenHerbMarketSale) error {
	if tx == nil || sale == nil {
		return fmt.Errorf("GARDEN_HERB_MARKET_SALE_INVALID")
	}
	entry := *sale
	entry.SeedKey = textfmt.FormatPlainValue(entry.SeedKey)
	entry.DayKey = textfmt.FormatPlainValue(entry.DayKey)
	if entry.UserID == 0 || entry.SeedKey == "" || entry.DayKey == "" {
		return fmt.Errorf("GARDEN_HERB_MARKET_SALE_INVALID")
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entry)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	*sale = entry
	return nil
}

func gardenOpenNextPlot(userID int64, expectedNo, expectedCost int) error {
	return storage.DB.Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.GardenPlot{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
			return err
		}
		if count >= gardenMaxPlots {
			return storage.ErrGardenPlotMax
		}
		nextNo := int(count) + 1
		cost := gardenPlotCosts[nextNo]
		if nextNo != expectedNo || cost != expectedCost {
			return errGardenPlotQuoteStale
		}
		if cost > 0 {
			if err := storage.ApplyPointDeltaInTx(tx, userID, -cost, "garden_plot_open", fmt.Sprintf("开垦第 %d 块灵田，消耗 %d 积分", nextNo, cost), "garden_plot", strconv.Itoa(nextNo)); err != nil {
				return err
			}
		}
		plot := model.GardenPlot{
			UserID:     userID,
			PlotNo:     nextNo,
			UnlockedAt: time.Now(),
		}
		if err := createGardenPlotInTx(tx, &plot); err != nil {
			return err
		}
		return nil
	})
}

func gardenBuySeed(userID int64, seedKey string) error {
	cfg, ok := GardenSeedByKey(seedKey)
	if !ok || !cfg.Purchasable {
		return storage.ErrGardenSeedNotAvailable
	}
	dayKey := storage.SignInDateKey(time.Now())

	return storage.DB.Transaction(func(tx *gorm.DB) error {
		purchase := model.GardenSeedPurchase{
			UserID:   userID,
			SeedKey:  cfg.Key,
			DayKey:   dayKey,
			Quantity: 0,
		}
		if err := createGardenSeedPurchaseIfMissingInTx(tx, &purchase); err != nil {
			return err
		}
		res := tx.Model(&model.GardenSeedPurchase{}).
			Where("user_id = ? AND seed_key = ? AND day_key = ? AND quantity < ?", userID, cfg.Key, dayKey, cfg.DailyLimit).
			UpdateColumn("quantity", gorm.Expr("quantity + 1"))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrGardenDailyLimit
		}
		if err := storage.ApplyPointDeltaInTx(tx, userID, -cfg.Price, "garden_seed_buy", fmt.Sprintf("购买【%s】，消耗 %d 积分", gardenPointDescriptionName(cfg.SeedName), cfg.Price), "garden_seed", cfg.Key); err != nil {
			return err
		}
		return GardenGrantInventoryInTx(tx, userID, cfg.SeedName, 1)
	})
}

func gardenPlantSeed(userID int64, plotNo int, seedKey string) error {
	cfg, ok := GardenSeedByKey(seedKey)
	if !ok {
		return storage.ErrGardenSeedUnknown
	}
	return storage.RetrySQLiteTransaction(storage.DB, func(tx *gorm.DB) error {
		var plot model.GardenPlot
		if err := tx.Where("user_id = ? AND plot_no = ?", userID, plotNo).First(&plot).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return storage.ErrGardenPlotNotFound
			}
			return err
		}
		var activeCount int64
		if err := tx.Model(&model.GardenPlanting{}).Where("plot_id = ? AND status = ?", plot.ID, gardenStatusGrowing).Count(&activeCount).Error; err != nil {
			return err
		}
		if activeCount > 0 {
			return storage.ErrGardenPlotBusy
		}
		res := tx.Model(&model.Inventory{}).
			Where("user_id = ? AND item_name = ? AND quantity > 0", userID, cfg.SeedName).
			UpdateColumn("quantity", gorm.Expr("quantity - 1"))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrGardenSeedNotEnough
		}
		experience, err := gardenExperience(tx, userID)
		if err != nil {
			return err
		}
		level := gardenLevels[gardenLevel(experience)-1]
		now := time.Now()
		planting := newGardenPlanting(userID, plot, cfg, level, now)
		if err := createGardenPlantingInTx(tx, &planting); err != nil {
			return err
		}
		return nil
	})
}

var errGardenUrgentQuoteChanged = errors.New("GARDEN_URGENT_QUOTE_CHANGED")

func GardenSellHerbQuantity(userID int64, seedKey string, requestedQty int) (int, int, error) {
	return gardenSellHerbQuantity(userID, seedKey, requestedQty, 0)
}

func gardenSellHerbQuantity(userID int64, seedKey string, qty int, quotedUrgentPrice int) (int, int, error) {
	cfg, ok := GardenSeedByKey(seedKey)
	if !ok {
		return 0, 0, storage.ErrGardenHerbNotSellable
	}
	basePrice := GardenHerbBaseSellPrice(cfg)
	if basePrice <= 0 {
		return 0, 0, storage.ErrGardenHerbNotSellable
	}
	if qty <= 0 {
		return 0, 0, storage.ErrGardenHerbQuantityInvalid
	}

	var gained int
	var soldQty int
	now := time.Now()
	dayKey := gardenHerbMarketDayKey(now)
	offer, hasOffer := gardenTodayHerbMarketOfferMap(now)[cfg.Key]
	hasUrgentOffer := hasOffer && offer.Price > basePrice && offer.Limit > 0
	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		if quotedUrgentPrice > 0 && (!hasUrgentOffer || offer.Price != quotedUrgentPrice) {
			return errGardenUrgentQuoteChanged
		}

		urgentQty := 0
		urgentPrice := basePrice
		if hasUrgentOffer {
			marketSale := model.GardenHerbMarketSale{
				UserID:   userID,
				SeedKey:  cfg.Key,
				DayKey:   dayKey,
				Quantity: 0,
			}
			if err := createGardenHerbMarketSaleIfMissingInTx(tx, &marketSale); err != nil {
				return err
			}

			var sale model.GardenHerbMarketSale
			if err := tx.Where("user_id = ? AND seed_key = ? AND day_key = ?", userID, cfg.Key, dayKey).First(&sale).Error; err != nil {
				return err
			}
			left := offer.Limit - sale.Quantity
			if left > 0 {
				urgentQty = qty
				if urgentQty > left {
					urgentQty = left
				}
				res := tx.Model(&model.GardenHerbMarketSale{}).
					Where("user_id = ? AND seed_key = ? AND day_key = ? AND quantity <= ?", userID, cfg.Key, dayKey, offer.Limit-urgentQty).
					UpdateColumn("quantity", gorm.Expr("quantity + ?", urgentQty))
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					urgentQty = 0
				}
				urgentPrice = offer.Price
			}
		}
		if quotedUrgentPrice > 0 && urgentQty != qty {
			return errGardenUrgentQuoteChanged
		}

		res := tx.Model(&model.Inventory{}).
			Where("user_id = ? AND item_name = ? AND quantity >= ?", userID, cfg.HerbName, qty).
			UpdateColumn("quantity", gorm.Expr("quantity - ?", qty))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return storage.ErrGardenHerbNotEnough
		}
		txGained := gardenSalePoints(qty, basePrice, urgentQty, urgentPrice)
		desc := fmt.Sprintf("药铺回收【%s】x%d，获得 %d 积分", gardenPointDescriptionName(cfg.HerbName), qty, txGained)
		if urgentQty > 0 {
			desc = fmt.Sprintf("药铺回收【%s】x%d，急收 x%d，获得 %d 积分", gardenPointDescriptionName(cfg.HerbName), qty, urgentQty, txGained)
		}
		if err := storage.ApplyPointDeltaInTx(tx, userID, txGained, "garden_herb_sell", desc, "garden_herb", cfg.Key); err != nil {
			return err
		}
		gained = txGained
		soldQty = qty
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return gained, soldQty, nil
}

func gardenBuyRecipe(userID int64, recipeKey string) error {
	cfg, ok := gardenRecipeByKey(recipeKey)
	if !ok {
		return storage.ErrGardenRecipeUnknown
	}
	return storage.DB.Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.GardenRecipeUnlock{}).Where("user_id = ? AND recipe_key = ?", userID, cfg.Key).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return storage.ErrGardenRecipeUnlocked
		}
		if err := storage.ApplyPointDeltaInTx(tx, userID, -cfg.UnlockPrice, "garden_recipe_unlock", fmt.Sprintf("参悟【%s】，消耗 %d 积分", gardenPointDescriptionName(cfg.Name), cfg.UnlockPrice), "garden_recipe", cfg.Key); err != nil {
			return err
		}
		unlock := model.GardenRecipeUnlock{
			UserID:     userID,
			RecipeKey:  cfg.Key,
			UnlockedAt: time.Now(),
		}
		if err := createGardenRecipeUnlockInTx(tx, &unlock); err != nil {
			return err
		}
		return nil
	})
}

func gardenAlchemy(userID int64, recipeKey string) (string, error) {
	cfg, ok := gardenRecipeByKey(recipeKey)
	if !ok {
		return "", storage.ErrGardenRecipeUnknown
	}

	err := storage.DB.Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.GardenRecipeUnlock{}).Where("user_id = ? AND recipe_key = ?", userID, cfg.Key).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return storage.ErrGardenRecipeLocked
		}
		for _, mat := range cfg.Materials {
			// 库存按物品原名（plain）存储与查询，此处扣减也必须用原名。
			// 之前误用 inventoryItemMarkdownName（markdown 转义）做 WHERE 匹配，
			// 当前因素材名不含 markdown 特殊字符而侥幸生效；一旦后续素材名
			// 含 _ * [ 反引号 等字符，将匹配不到已持有库存导致炼丹静默失败。
			res := tx.Model(&model.Inventory{}).
				Where("user_id = ? AND item_name = ? AND quantity >= ?", userID, mat.ItemName, mat.Quantity).
				UpdateColumn("quantity", gorm.Expr("quantity - ?", mat.Quantity))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return storage.ErrGardenMaterialNotEnough
			}
		}
		if cfg.AlchemyCost > 0 {
			if err := storage.ApplyPointDeltaInTx(tx, userID, -cfg.AlchemyCost, "garden_alchemy_cost", fmt.Sprintf("炼制【%s】，炉火消耗 %d 积分", gardenPointDescriptionName(cfg.ProductName), cfg.AlchemyCost), "garden_recipe", cfg.Key); err != nil {
				return err
			}
		}
		if err := GardenGrantInventoryInTx(tx, userID, cfg.ProductName, 1); err != nil {
			return err
		}
		res := tx.Create(&model.GardenAlchemyRecord{UserID: userID, RecipeKey: cfg.Key, ProductName: cfg.ProductName, Quantity: 1, CreatedAt: time.Now()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("GARDEN_ALCHEMY_RECORD_CREATE_MISSED")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return cfg.ProductName, nil
}

func GardenGrantInventoryInTx(tx *gorm.DB, userID int64, itemName string, quantity int) error {
	itemName = strings.TrimSpace(itemName)
	if tx == nil || userID == 0 || itemName == "" || quantity <= 0 {
		return fmt.Errorf("INVALID_INVENTORY_GRANT")
	}
	res := tx.Clauses(InventoryQuantityUpsertClause(quantity)).Create(&model.Inventory{
		UserID:   userID,
		ItemName: itemName,
		Quantity: quantity,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("INVENTORY_GRANT_MISSED")
	}
	return nil
}

func InventoryQuantityUpsertClause(quantity int) clause.OnConflict {
	return clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "item_name"}},
		TargetWhere: clause.Where{Exprs: []clause.Expression{
			clause.Eq{Column: clause.Column{Name: "deleted_at"}, Value: nil},
		}},
		// SQLite otherwise promotes an overflowing sum to REAL.
		Where: clause.Where{Exprs: []clause.Expression{gorm.Expr("quantity BETWEEN 0 AND ?", math.MaxInt-quantity)}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"quantity":   gorm.Expr("quantity + ?", quantity),
			"updated_at": time.Now(),
		}),
	}
}

func gardenUserPlotsWithError(userID int64) ([]model.GardenPlot, error) {
	var plots []model.GardenPlot
	if err := storage.DB.Where("user_id = ?", userID).Order("plot_no asc").Find(&plots).Error; err != nil {
		return plots, err
	}
	return plots, nil
}

func gardenActivePlantingsByPlotWithError(userID int64) (map[uint]model.GardenPlanting, error) {
	var plantings []model.GardenPlanting
	if err := storage.DB.Where("user_id = ? AND status = ?", userID, gardenStatusGrowing).Find(&plantings).Error; err != nil {
		return map[uint]model.GardenPlanting{}, err
	}
	result := make(map[uint]model.GardenPlanting, len(plantings))
	for _, planting := range plantings {
		result[planting.PlotID] = planting
	}
	return result, nil
}
