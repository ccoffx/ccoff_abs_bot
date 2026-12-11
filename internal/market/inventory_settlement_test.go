package market

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

func setupInventorySettlement(t *testing.T) uint {
	t.Helper()
	setupCodeOwnershipTest(t)
	if err := storage.DB.AutoMigrate(&model.Inventory{}); err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Exec(`CREATE UNIQUE INDEX idx_test_inventory ON inventories(user_id, item_name) WHERE deleted_at IS NULL`).Error; err != nil {
		t.Fatal(err)
	}
	if err := storage.DB.Create(&model.Inventory{UserID: 1, ItemName: "测试物品", Quantity: 5}).Error; err != nil {
		t.Fatal(err)
	}
	id, err := createMarketplaceInventoryListing(1, "seller", "测试物品", 100, 5)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func inventorySettlementQuantity(t *testing.T, user int64) int {
	t.Helper()
	var quantity int
	if err := storage.DB.Model(&model.Inventory{}).Where("user_id = ?", user).
		Select("COALESCE(SUM(quantity), 0)").Scan(&quantity).Error; err != nil {
		t.Fatal(err)
	}
	return quantity
}

func TestSellerOrderListDistinguishesBuyersWithSameNickname(t *testing.T) {
	id := setupInventorySettlement(t)
	if err := storage.DB.Model(&model.User{}).Where("telegram_id IN ?", []int64{2, 3}).Update("nickname", "同名买家").Error; err != nil {
		t.Fatal(err)
	}
	orders := make(map[int64]uint)
	for _, buyer := range []int64{2, 3} {
		result, err := purchaseMarketplaceListing(buyer, id, 1, "")
		if err != nil {
			t.Fatal(err)
		}
		orders[buyer] = result.PurchaseIDs[0]
	}
	bot, msg, last := newMarketplacePricingBot(t)
	handleMarketplaceListingOrders(bot, msg, fmt.Sprintf("交易行订单 %d", id))
	text := last()
	for buyer, order := range orders {
		_, block, found := strings.Cut(text, fmt.Sprintf("订单 #%d｜", order))
		block, _, _ = strings.Cut(block, "\n\n")
		if !found || !strings.Contains(block, "买家：同名买家") || !strings.Contains(block, fmt.Sprintf("买家 TG ID：%d", buyer)) {
			t.Fatalf("seller cannot match buyer %d to order %d: %s", buyer, order, text)
		}
	}
}

func TestMarketplacePurchaseRefreshesBuyerNameForNoticeAndOrders(t *testing.T) {
	id := setupInventorySettlement(t)
	if err := storage.DB.Model(&model.User{}).Where("telegram_id = ?", 2).Update("display_name", "old_buyer").Error; err != nil {
		t.Fatal(err)
	}
	bot, msg, last := newMarketplacePricingBot(t)
	msg.From.ID, msg.From.UserName, msg.Chat.ID = 2, "new_buyer", 2
	executeMarketplaceBuy(bot, msg, id, 1)
	if got := last(); !strings.Contains(got, "买家：new_buyer（Telegram ID：2）") || strings.Contains(got, "old_buyer") {
		t.Fatalf("seller notice showed the wrong buyer: %s", got)
	}

	msg.From.ID, msg.Chat.ID = 1, 1
	handleMarketplaceListingOrders(bot, msg, fmt.Sprintf("交易行订单 %d", id))
	if got := last(); !strings.Contains(got, "买家：new_buyer") ||
		!strings.Contains(got, "买家 TG ID：2") || strings.Contains(got, "old_buyer") {
		t.Fatalf("seller order list showed the wrong buyer: %s", got)
	}
}

func TestMarketplaceSellerNoticeAndOrdersPreserveBackticksInNicknames(t *testing.T) {
	id := setupInventorySettlement(t)
	buyerName := "发送" + "`星河`"
	sellerName := "例如" + "`天河`"
	for userID, nickname := range map[int64]string{1: sellerName, 2: buyerName} {
		var user model.User
		if err := storage.DB.Where("telegram_id = ?", userID).Take(&user).Error; err != nil {
			t.Fatal(err)
		}
		if err := storage.ApplyNickname(storage.DB, userID, user.ID, user.NicknameVersion, nickname, 0); err != nil {
			t.Fatal(err)
		}
	}

	bot, msg, last := newMarketplacePricingBot(t)
	msg.From.ID, msg.Chat.ID = 2, 2
	executeMarketplaceBuy(bot, msg, id, 1)
	if got := last(); !strings.Contains(got, "买家："+buyerName+"（Telegram ID：2）") {
		t.Fatalf("seller notice lost nickname characters: %q", got)
	}

	msg.From.ID, msg.Chat.ID = 1, 1
	handleMarketplaceListingOrders(bot, msg, fmt.Sprintf("交易行订单 %d", id))
	if got := last(); !strings.Contains(got, "买家："+buyerName+"｜卖家："+sellerName) {
		t.Fatalf("order list lost nickname characters: %q", got)
	}
}

func TestInventoryPurchaseAndCloseConserveStockAndPoints(t *testing.T) {
	id := setupInventorySettlement(t)
	result, err := purchaseMarketplaceListing(2, id, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Quantity != 2 || result.GrossAmount != 200 || result.FeeAmount != 10 || result.SellerAmount != 190 {
		t.Fatalf("incorrect settlement: %+v", result)
	}
	refund, err := closeMarketplaceListingInTx(storage.DB, 1, id)
	if err != nil {
		t.Fatal(err)
	}
	if refund != 3 || inventorySettlementQuantity(t, 1) != 3 || inventorySettlementQuantity(t, 2) != 2 {
		t.Fatal("purchase or close created/lost inventory")
	}
	if _, err := closeMarketplaceListingInTx(storage.DB, 1, id); !errors.Is(err, storage.ErrMarketplaceCloseNotFound) {
		t.Fatalf("closed stock refunded again: %v", err)
	}
	var orders []model.MarketplacePurchase
	if err := storage.DB.Where("listing_id = ?", id).Find(&orders).Error; err != nil {
		t.Fatal(err)
	}
	if len(orders) != 2 {
		t.Fatalf("expected two item receipts: %+v", orders)
	}
	for _, order := range orders {
		if order.Quantity != 1 || order.GrossAmount != 100 || order.FeeAmount != 5 || order.SellerAmount != 95 {
			t.Fatalf("receipt differs from actual settlement: %+v", order)
		}
	}
	for user, want := range map[int64]int{1: 1190, 2: 800} {
		var account model.User
		if err := storage.DB.Where("telegram_id = ?", user).First(&account).Error; err != nil {
			t.Fatal(err)
		}
		if account.Points != want {
			t.Fatalf("user %d points=%d want=%d", user, account.Points, want)
		}
	}
}

func TestInventorySettlementRejectsMissingOrInconsistentItem(t *testing.T) {
	for _, itemName := range []string{"", "其他物品", " 测试物品 "} {
		t.Run(itemName, func(t *testing.T) {
			id := setupInventorySettlement(t)
			if err := storage.DB.Model(&model.MarketplaceListing{}).Where("id = ?", id).Update("item_name", itemName).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := purchaseMarketplaceListing(2, id, 1, ""); !errors.Is(err, storage.ErrInvalidMarketplaceListing) {
				t.Fatalf("invalid asset was purchased: %v", err)
			}
			if _, err := closeMarketplaceListingInTx(storage.DB, 1, id); !errors.Is(err, storage.ErrInvalidMarketplaceListing) {
				t.Fatalf("invalid asset was refunded: %v", err)
			}
			if inventorySettlementQuantity(t, 1) != 0 || inventorySettlementQuantity(t, 2) != 0 {
				t.Fatal("invalid listing granted invented inventory")
			}
			var stock int64
			if err := storage.DB.Model(&model.MarketplaceSecret{}).Where("listing_id = ? AND status = ?", id, marketplaceSecretAvailable).Count(&stock).Error; err != nil {
				t.Fatal(err)
			}
			var transactions int64
			if err := storage.DB.Model(&model.PointTransaction{}).Count(&transactions).Error; err != nil {
				t.Fatal(err)
			}
			if stock != 5 || transactions != 0 {
				t.Fatalf("failed settlement changed stock or points: stock=%d transactions=%d", stock, transactions)
			}
		})
	}
}

func TestMarketplacePurchaseRejectsNonpositiveQuantity(t *testing.T) {
	id := setupInventorySettlement(t)
	for _, quantity := range []int{0, -1} {
		if _, err := purchaseMarketplaceListing(2, id, quantity, ""); !errors.Is(err, storage.ErrInvalidMarketplaceListing) {
			t.Fatalf("invalid quantity %d became a purchase: %v", quantity, err)
		}
	}
	if inventorySettlementQuantity(t, 2) != 0 {
		t.Fatal("invalid quantity delivered inventory")
	}
}
