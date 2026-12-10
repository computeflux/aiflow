package workitem

import (
	"context"
	"errors"
	"testing"

	"github.com/wetee/ai-workflow/internal/db"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	glogger "gorm.io/gorm/logger"
)

// newCardLinkStore 内存 sqlite + work_items 表（LatestItemForCard 只查工作项，卡是入参）。
func newCardLinkStore(t *testing.T) *Store {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: glogger.Default.LogMode(glogger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := gdb.AutoMigrate(&db.WorkItem{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	return NewStore(gdb)
}

// TestLatestItemForCard 卡片↔工作项关联的唯一口径（finish / approve / skip-review 共用）：
// work_item_no 是真实工作项号 → 按号查；"card-<id>"（分诊卡关联）或空 → 按 card_id 反查最新。
func TestLatestItemForCard(t *testing.T) {
	ctx := context.Background()
	store := newCardLinkStore(t)

	create := func(no string, cardID uint) {
		t.Helper()
		it := db.WorkItem{No: no, Kind: KindRequirement, Title: no, Source: SourceManual, Status: StatusQueued, CardID: &cardID}
		if err := store.database.Create(&it).Error; err != nil {
			t.Fatalf("create %s: %v", no, err)
		}
	}
	create("wi-old", 10) // id 较小
	create("wi-new", 10) // id 较大（同卡两条：重跑/重建场景）
	create("wi-other", 11)

	cases := []struct {
		name string
		card db.BoardCard
		want string // 期望命中的工作项号；"" = 期望 ErrRecordNotFound
	}{
		{"work_item_no 优先于 card_id 反查", db.BoardCard{ID: 10, WorkItemNo: "wi-old"}, "wi-old"},
		{"card- 前缀是分诊卡关联 → 按 card_id 反查最新", db.BoardCard{ID: 10, WorkItemNo: "card-10"}, "wi-new"},
		{"work_item_no 为空 → 按 card_id 反查最新", db.BoardCard{ID: 10}, "wi-new"},
		{"无关联工作项 → ErrRecordNotFound", db.BoardCard{ID: 999}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := LatestItemForCard(ctx, store, &c.card)
			if c.want == "" {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("期望 ErrRecordNotFound，得到 %v（item=%+v）", err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got.No != c.want {
				t.Errorf("命中 %s，期望 %s", got.No, c.want)
			}
		})
	}
}
