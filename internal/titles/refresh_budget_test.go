package titles

import (
	"context"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm/logger"

	"ccoff-abs-bot/internal/model"
	"ccoff-abs-bot/internal/storage"
)

type traceProbe struct {
	logger.Interface
	n int
}

func (p *traceProbe) Trace(context.Context, time.Time, func() (string, int64), error) { p.n++ }
func TestIdleTitlesQueryBudget(t *testing.T) {
	setupTitleTestDB(t)
	p := &traceProbe{Interface: storage.DB.Logger}
	storage.DB.Logger = p
	prev := 2
	for _, size := range []int{100, 200} {
		users := []model.User{}
		for i := prev; i < size; i++ {
			users = append(users, model.User{TelegramID: int64(i + 100), Username: fmt.Sprint(i), AbsUserID: fmt.Sprint(i)})
		}
		if err := storage.DB.CreateInBatches(users, 50).Error; err != nil {
			t.Fatal(err)
		}
		if err := RefreshDefaults(); err != nil {
			t.Fatal(err)
		}
		p.n = 0
		start := time.Now()
		if err := RefreshDefaults(); err != nil {
			t.Fatal(err)
		}
		if p.n > 2 {
			t.Fatalf("%d unchanged accounts took %d statements in %v", size, p.n, time.Since(start))
		}
		prev = size
	}
}

func TestTitleQueueSurvivesRollbackAndRefreshesOnlyRealmChanges(t *testing.T) {
	setupTitleTestDB(t)
	db := storage.DB
	if err := InitializeDefaultQueue(db); err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(true); err != nil {
		t.Fatal(err)
	}
	first := titleTestEquipment(t, -100, 1)
	if err := db.Model(&model.User{}).Where("telegram_id=?", 1).Update("points", 12).Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Table("title_default_queue").Count(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if err := db.Model(&model.Cultivation{}).Where("user_id=?", 1).Update("minor_realm", 4).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TRIGGER reject_title BEFORE UPDATE ON title_equipments BEGIN SELECT RAISE(ABORT,'test rollback'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(false); err == nil {
		t.Fatal("failed write acknowledged")
	}
	if err := db.Table("title_default_queue").Count(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if err := db.Exec("DROP TRIGGER reject_title").Error; err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(false); err != nil {
		t.Fatal(err)
	}
	after := titleTestEquipment(t, -100, 1)
	if after.Version != first.Version+1 || after.DesiredTag != "四星斗师" {
		t.Fatal(after)
	}
	if err := db.Model(&model.User{}).Where("telegram_id=?", 1).Update("status", "unbound").Error; err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(false); err != nil {
		t.Fatal(err)
	}
	if e := titleTestEquipment(t, -100, 1); e.DesiredTag != "" {
		t.Fatal(e)
	}
}

func TestLegacyTitleNullFields(t *testing.T) {
	setupTitleTestDB(t)
	db := storage.DB
	if err := InitializeDefaultQueue(db); err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(true); err != nil {
		t.Fatal(err)
	}
	initial := titleTestEquipment(t, -100, 1)
	if err := db.Exec("UPDATE title_equipments SET desired_tag=NULL WHERE user_id=1").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Cultivation{}).Where("user_id=1").Update("minor_realm", 4).Error; err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(false); err != nil {
		t.Fatal(err)
	}
	if got := titleTestEquipment(t, -100, 1); got.DesiredTag != "四星斗师" || got.Version != initial.Version+1 {
		t.Fatalf("incremental repair failed: %+v", got)
	}
	if err := db.Exec("UPDATE title_equipments SET title_key=NULL WHERE user_id=1").Error; err != nil {
		t.Fatal(err)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if got := titleTestEquipment(t, -100, 1); got.TitleKey != RealmKey || got.Version != initial.Version+2 {
		t.Fatalf("full repair failed: %+v", got)
	}
}

func TestInvalidRealmDoesNotBlockOtherTitleUpdates(t *testing.T) {
	setupTitleTestDB(t)
	db := storage.DB
	if err := InitializeDefaultQueue(db); err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(true); err != nil {
		t.Fatal(err)
	}
	first := titleTestEquipment(t, -100, 1)
	if err := db.Exec("UPDATE cultivations SET major_realm=999 WHERE user_id=1").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Cultivation{UserID: 2, MajorRealm: 2, MinorRealm: 4}).Error; err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(false); err != nil {
		t.Fatal(err)
	}
	if got := titleTestEquipment(t, -100, 1); got.Version != first.Version || got.DesiredTag != first.DesiredTag {
		t.Fatal(got)
	}
	if got := titleTestEquipment(t, -100, 2); got.DesiredTag != "四星斗师" {
		t.Fatal(got)
	}
	if err := db.Exec("UPDATE cultivations SET major_realm=2,minor_realm=4 WHERE user_id=1").Error; err != nil {
		t.Fatal(err)
	}
	if err := refreshChangedDefaults(false); err != nil {
		t.Fatal(err)
	}
	if got := titleTestEquipment(t, -100, 1); got.DesiredTag != "四星斗师" {
		t.Fatal(got)
	}
}

func TestLegacyNullStatusDefaultTitle(t *testing.T) {
	setupTitleTestDB(t)
	if err := storage.DB.Exec("UPDATE users SET status=NULL WHERE telegram_id=1").Error; err != nil {
		t.Fatal(err)
	}
	want, bound, err := RealmTitleInTx(storage.DB, 1)
	if err != nil || !bound {
		t.Fatal(err, bound)
	}
	if err := RefreshDefaults(); err != nil {
		t.Fatal(err)
	}
	if got := titleTestEquipment(t, -100, 1); got.DesiredTag != want {
		t.Fatal(got.DesiredTag, want)
	}
}
