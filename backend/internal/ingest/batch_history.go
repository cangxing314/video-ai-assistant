package ingest

import (
	"context"
	"time"

	"videoassistant/backend/internal/paging"
)

type BatchSummary struct {
	ID              string    `json:"id"`
	CollectionID    string    `json:"collection_id"`
	CollectionTitle string    `json:"collection_title"`
	ItemCount       int       `json:"item_count"`
	CreatedAt       time.Time `json:"created_at"`
}

func (s *Service) ListBatches(ctx context.Context, owner, before string, limit int) (paging.Page[BatchSummary], error) {
	query := s.repo.db.WithContext(ctx).Table("import_batches AS b").
		Select("b.id, b.collection_id, c.title AS collection_title, b.created_at, "+
			"(SELECT COUNT(*) FROM import_items i WHERE i.batch_id = b.id AND i.owner_id = b.owner_id) AS item_count").
		Joins("JOIN collections c ON c.id = b.collection_id AND c.owner_id = b.owner_id").
		Where("b.owner_id = ?", owner)
	return paging.Recent(query, "import_batches", "b", owner, before, limit, func(batch BatchSummary) string { return batch.ID })
}
