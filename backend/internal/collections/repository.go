package collections

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
)

type Collection struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Revision uint64 `json:"revision"`
}

type Member struct {
	VideoID  string `json:"video_id"`
	Position uint64 `json:"position"`
}

type collectionRow struct {
	Collection
	OwnerID      string
	NextPosition uint64
}

type RevisionConflict struct {
	Current uint64
}

func (RevisionConflict) Error() string { return "collection revision has changed" }

var (
	ErrNotFound = errors.New("resource not found")
)

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) create(ctx context.Context, owner, title, key string) (Collection, error) {
	const scope = "collection.create"
	digest := idempotency.Digest([]byte(title))
	var result Collection
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return mapNotFound(err)
		}
		now := time.Now().UTC()
		previous, err := idempotency.Lookup(tx, owner, scope, key, digest, now)
		if err != nil {
			return err
		}
		if previous != "" {
			current, err := loadCollection(tx, owner, previous, false)
			result = current.Collection
			return err
		}

		result = Collection{ID: uuid.NewString(), Title: title, Revision: 1}
		if err := tx.Table("collections").Create(&collectionRow{
			Collection: result, OwnerID: owner, NextPosition: 1,
		}).Error; err != nil {
			return err
		}
		return idempotency.Remember(tx, owner, scope, key, digest, result.ID, now)
	})
	return result, err
}

func (r *Repository) list(ctx context.Context, owner, after string, limit int) ([]Collection, error) {
	items := make([]Collection, 0, limit)
	err := r.db.WithContext(ctx).Table("collections").Select("id, title, revision").
		Where("owner_id = ? AND id > ?", owner, after).Order("id").Limit(limit).Find(&items).Error
	return items, err
}

func (r *Repository) get(ctx context.Context, owner, id string) (Collection, error) {
	row, err := loadCollection(r.db.WithContext(ctx), owner, id, false)
	return row.Collection, err
}

func (r *Repository) rename(ctx context.Context, owner, id, title string, revision uint64) (Collection, error) {
	return r.change(ctx, owner, id, func(_ *gorm.DB, row *collectionRow) (bool, error) {
		if row.Revision != revision {
			return false, RevisionConflict{row.Revision}
		}
		if row.Title == title {
			return false, nil
		}
		row.Title = title
		return true, nil
	})
}

func (r *Repository) listMembers(ctx context.Context, owner, id string, after, revision uint64, limit int) ([]Member, uint64, error) {
	items := make([]Member, 0, limit)
	var current uint64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := loadCollection(tx, owner, id, false)
		if err != nil {
			return err
		}
		current = row.Revision
		if revision != 0 && revision != current {
			return RevisionConflict{current}
		}
		return visibleMembers(tx, &row).Where("m.position > ?", after).
			Order("m.position").Limit(limit).Find(&items).Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return items, current, err
}

func (r *Repository) addMember(ctx context.Context, owner, id, videoID string) (Collection, error) {
	return r.change(ctx, owner, id, func(tx *gorm.DB, row *collectionRow) (bool, error) {
		var video struct{ ID string }
		err := tx.Table("videos").Select("id").Where("owner_id = ? AND id = ? AND deleted_at IS NULL", owner, videoID).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&video).Error
		if err != nil {
			return false, mapNotFound(err)
		}
		_, err = loadMember(tx, row, videoID)
		if err == nil {
			return false, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return false, err
		}
		err = tx.Table("collection_items").Create(map[string]any{
			"owner_id": owner, "collection_id": id, "video_id": videoID, "position": row.NextPosition,
			"membership_id": uuid.NewString(),
		}).Error
		row.NextPosition++
		return true, err
	})
}

func (r *Repository) removeMember(ctx context.Context, owner, id, videoID string) error {
	_, err := r.change(ctx, owner, id, func(tx *gorm.DB, _ *collectionRow) (bool, error) {
		result := tx.Exec("DELETE FROM collection_items WHERE owner_id = ? AND collection_id = ? AND video_id = ?", owner, id, videoID)
		if result.Error != nil {
			return false, result.Error
		}
		if result.RowsAffected == 0 {
			return false, ErrNotFound
		}
		return true, nil
	})
	return err
}

func (r *Repository) moveMember(ctx context.Context, owner, id, videoID string, before *string, revision uint64) (Collection, error) {
	return r.change(ctx, owner, id, func(tx *gorm.DB, row *collectionRow) (bool, error) {
		if row.Revision != revision {
			return false, RevisionConflict{row.Revision}
		}
		source, err := loadMember(tx, row, videoID)
		if err != nil {
			return false, err
		}
		destination := row.NextPosition
		if before != nil {
			target, err := loadMember(tx, row, *before)
			if err != nil {
				return false, err
			}
			destination = target.Position
		}
		if destination == source.Position {
			return false, nil
		}
		return rotateMembers(tx, row, source, destination)
	})
}

func (r *Repository) change(ctx context.Context, owner, id string, operation func(*gorm.DB, *collectionRow) (bool, error)) (Collection, error) {
	var result Collection
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return mapNotFound(err)
		}
		row, err := loadCollection(tx, owner, id, true)
		if err != nil {
			return err
		}
		changed, err := operation(tx, &row)
		if err != nil {
			return err
		}
		if changed {
			row.Revision++
			err = tx.Table("collections").Where("owner_id = ? AND id = ?", owner, id).Updates(map[string]any{
				"title": row.Title, "revision": row.Revision, "next_position": row.NextPosition,
			}).Error
		}
		result = row.Collection
		return err
	})
	return result, err
}

func loadCollection(db *gorm.DB, owner, id string, lock bool) (collectionRow, error) {
	var row collectionRow
	query := db.Table("collections").Where("owner_id = ? AND id = ?", owner, id)
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := query.Take(&row).Error
	return row, mapNotFound(err)
}

func visibleMembers(db *gorm.DB, row *collectionRow) *gorm.DB {
	return db.Table("collection_items AS m").Select("m.video_id, m.position").
		Joins("JOIN videos AS v ON v.id = m.video_id AND v.owner_id = m.owner_id AND v.deleted_at IS NULL").
		Where("m.owner_id = ? AND m.collection_id = ?", row.OwnerID, row.ID)
}

func loadMember(db *gorm.DB, row *collectionRow, videoID string) (Member, error) {
	var result Member
	err := visibleMembers(db, row).Where("m.video_id = ?", videoID).Take(&result).Error
	return result, mapNotFound(err)
}

func rotateMembers(tx *gorm.DB, row *collectionRow, source Member, destination uint64) (bool, error) {
	forward := source.Position < destination
	freePosition := source.Position
	scannedPosition := source.Position
	changed := false
	for {
		query := visibleMembers(tx, row).Limit(128)
		if forward {
			query = query.Where("m.position > ? AND m.position < ?", scannedPosition, destination).Order("m.position ASC")
		} else {
			query = query.Where("m.position < ? AND m.position >= ?", scannedPosition, destination).Order("m.position DESC")
		}
		// The held collection lock excludes concurrent changes to member positions.
		// Exclude the temporary position and scan only rows that have yet to move.
		var members []Member
		if err := query.Find(&members).Error; err != nil {
			return false, err
		}
		if len(members) == 0 {
			break
		}
		if !changed {
			// Keep the unique constraint satisfied by freeing one position at a time.
			if err := setPosition(tx, row, source.VideoID, row.NextPosition); err != nil {
				return false, err
			}
			changed = true
		}
		for _, member := range members {
			if err := setPosition(tx, row, member.VideoID, freePosition); err != nil {
				return false, err
			}
			freePosition = member.Position
			scannedPosition = member.Position
		}
	}
	if !changed {
		return false, nil
	}
	return true, setPosition(tx, row, source.VideoID, freePosition)
}

func setPosition(tx *gorm.DB, row *collectionRow, videoID string, position uint64) error {
	return tx.Table("collection_items").Where("collection_id = ? AND owner_id = ? AND video_id = ?", row.ID, row.OwnerID, videoID).
		Update("position", position).Error
}

func mapNotFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}
