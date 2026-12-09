package workitem

import (
	"context"

	"github.com/wetee/ai-workflow/internal/db"
)

// LatestItemForCard 找卡片关联的工作项（卡片 ↔ 工作项关联的**唯一收口**；
// 此前 finish / approve / skip-review 各 handler 重复同一段查询逻辑，
// 改关联口径要同步改多处，漏一处就行为分叉）。
//
// 口径：
//   - card.work_item_no 是真实工作项号（非空且不是 "card-<id>" 分诊卡关联）→ 按号查；
//   - 否则 → 按 card_id 反查最新一条（旧数据可能没回填工作项号）。
//
// 未找到 → gorm.ErrRecordNotFound。
func LatestItemForCard(ctx context.Context, store *Store, card *db.BoardCard) (*db.WorkItem, error) {
	q := store.database.WithContext(ctx).Where("card_id = ?", card.ID)
	if card.WorkItemNo != "" && !IsCardRef(card.WorkItemNo) {
		q = store.database.WithContext(ctx).Where("no = ?", card.WorkItemNo)
	}
	var item db.WorkItem
	if err := q.Order("id DESC").First(&item).Error; err != nil {
		return nil, err
	}
	return &item, nil
}
