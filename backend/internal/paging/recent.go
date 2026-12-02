package paging

import "gorm.io/gorm"

type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// Recent paginates a query already restricted to the owner. The anchor must also belong to that owner.
// table and alias are fixed identifiers supplied by the repository.
func Recent[T any](query *gorm.DB, table, alias, owner, before string, limit int, id func(T) string) (Page[T], error) {
	if before != "" {
		query = query.Joins("JOIN "+table+" AS anchor ON anchor.id = ? AND anchor.owner_id = ? "+
			"AND ("+alias+".created_at, "+alias+".id) < (anchor.created_at, anchor.id)", before, owner)
	}
	result := Page[T]{Items: make([]T, 0, limit)}
	err := query.Order(alias + ".created_at DESC, " + alias + ".id DESC").Limit(limit + 1).Find(&result.Items).Error
	if err == nil && len(result.Items) > limit {
		result.Items = result.Items[:limit]
		cursor := id(result.Items[limit-1])
		result.NextCursor = &cursor
	}
	return result, err
}
