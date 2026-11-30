package ingest

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/tasks"
)

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) replay(ctx context.Context, owner string, request action) (string, error) {
	return idempotency.Lookup(r.db.WithContext(ctx), owner, request.scope, request.key, request.digest, time.Now())
}

func (r *Repository) write(ctx context.Context, owner string, request action, change func(*gorm.DB) (string, error)) (string, error) {
	var resource string
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return found(err)
		}
		now := time.Now().UTC()
		var err error
		resource, err = idempotency.Lookup(tx, owner, request.scope, request.key, request.digest, now)
		if err != nil || resource != "" {
			return err
		}
		resource, err = change(tx)
		if err != nil {
			return err
		}
		return idempotency.Remember(tx, owner, request.scope, request.key, request.digest, resource, now)
	})
	return resource, err
}

func (r *Repository) createUpload(ctx context.Context, owner string, body UploadRequest, digest []byte, expires time.Time, request action) (uploadRow, error) {
	id, err := r.write(ctx, owner, request, func(tx *gorm.DB) (string, error) {
		id := uuid.NewString()
		return id, tx.Table("upload_intents").Create(map[string]any{
			"id": id, "owner_id": owner, "staging_object_key": storage.StagingKey(id),
			"content_type": body.ContentType, "size_bytes": body.SizeBytes, "content_sha256": digest, "expires_at": expires,
		}).Error
	})
	if err != nil {
		return uploadRow{}, err
	}
	return r.upload(ctx, owner, id)
}

func (r *Repository) upload(ctx context.Context, owner, id string) (uploadRow, error) {
	query := r.db.WithContext(ctx).Table("upload_intents").Where("id = ?", id)
	if owner != "" {
		query = query.Where("owner_id = ?", owner)
	}
	var row uploadRow
	err := query.Take(&row).Error
	return row, found(err)
}

func lockedUpload(tx *gorm.DB, owner, id string) (uploadRow, error) {
	var row uploadRow
	err := tx.Table("upload_intents").Where("owner_id = ? AND id = ?", owner, id).
		Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row).Error
	return row, found(err)
}

func (r *Repository) createBatch(ctx context.Context, owner, collection string, selections []Selection, request action) (Batch, error) {
	id, err := r.write(ctx, owner, request, func(tx *gorm.DB) (string, error) {
		var row struct{ NextPosition uint64 }
		err := tx.Table("collections").Select("next_position").Where("owner_id = ? AND id = ?", owner, collection).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row).Error
		if err != nil {
			return "", found(err)
		}
		batch := uuid.NewString()
		if err := tx.Table("import_batches").Create(map[string]any{
			"id": batch, "owner_id": owner, "collection_id": collection, "first_position": row.NextPosition,
		}).Error; err != nil {
			return "", err
		}
		for index, selection := range selections {
			upload, err := lockedUpload(tx, owner, selection.UploadID)
			if err != nil {
				return "", err
			}
			if err := unclaimed(tx, upload); err != nil {
				return "", err
			}
			if err := uploadUsable(upload, selection.SourceKind); err != nil {
				return "", err
			}
			options, _ := json.Marshal(selection.ProcessingOptions)
			if err := tx.Table("import_items").Create(map[string]any{
				"id": uuid.NewString(), "owner_id": owner, "batch_id": batch, "upload_id": upload.ID,
				"ordinal": index + 1, "title": selection.Title, "source_kind": selection.SourceKind,
				"processing_options": string(options),
			}).Error; err != nil {
				return "", err
			}
		}
		return batch, tx.Table("collections").Where("owner_id = ? AND id = ?", owner, collection).
			Update("next_position", row.NextPosition+uint64(len(selections))).Error
	})
	if err != nil {
		return Batch{}, err
	}
	return r.batch(ctx, owner, id)
}

func (r *Repository) batch(ctx context.Context, owner, id string) (Batch, error) {
	var result Batch
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := loadBatch(tx, owner, id)
		if err != nil {
			return err
		}
		result = Batch{ID: row.ID, CollectionID: row.CollectionID, Counts: map[string]int{
			awaitingUpload: 0, queued: 0, "running": 0, "retry_wait": 0, "succeeded": 0,
			failed: 0, "cancel_requested": 0, "cancelled": 0,
		}}
		var rows []itemRow
		if err := itemsQuery(tx, owner, id).Order("i.ordinal").Find(&rows).Error; err != nil {
			return err
		}
		result.Items, err = itemResponses(tx, owner, rows)
		for _, item := range result.Items {
			result.Counts[item.Status]++
		}
		return err
	})
	return result, err
}

func (r *Repository) item(ctx context.Context, owner, batch, id string) (Item, error) {
	view, err := r.batch(ctx, owner, batch)
	if err != nil {
		return Item{}, err
	}
	for _, item := range view.Items {
		if item.ID == id {
			return item, nil
		}
	}
	return Item{}, ErrNotFound
}

func (r *Repository) bindBatchConfirmation(ctx context.Context, owner, batch string, request action) error {
	_, err := r.write(ctx, owner, request, func(tx *gorm.DB) (string, error) {
		_, err := loadBatch(tx, owner, batch)
		return batch, err
	})
	return err
}

func (r *Repository) confirmItem(ctx context.Context, owner, batch, id string, request action, media inspection) (Item, error) {
	_, err := r.write(ctx, owner, request, func(tx *gorm.DB) (string, error) {
		group, err := loadBatch(tx, owner, batch)
		if err != nil {
			return "", err
		}
		var item itemRow
		if err := tx.Table("import_items").Where("owner_id = ? AND batch_id = ? AND id = ?", owner, batch, id).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&item).Error; err != nil {
			return "", found(err)
		}
		if item.Status != awaitingUpload {
			return id, nil
		}
		upload, err := lockedUpload(tx, owner, item.UploadID)
		if err != nil {
			return "", err
		}
		if err := uploadUsable(upload, item.SourceKind); err != nil {
			media.Err = err
		}
		if media.Err != nil {
			status := failed
			if errors.Is(media.Err, storage.ErrIncomplete) {
				status = awaitingUpload
			}
			return id, tx.Table("import_items").Where("id = ? AND status = ?", id, awaitingUpload).
				Updates(map[string]any{"status": status, "error_code": ErrorCode(media.Err)}).Error
		}
		var options []string
		if err := json.Unmarshal(item.ProcessingOptions, &options); err != nil {
			return "", err
		}
		// Member insertions and reordering share the collection row lock.
		var collection struct{ ID string }
		if err := tx.Table("collections").Select("id").Where("owner_id = ? AND id = ?", owner, group.CollectionID).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&collection).Error; err != nil {
			return "", found(err)
		}
		video, version, err := acceptSource(tx, upload, Selection{Title: item.Title, SourceKind: item.SourceKind, ProcessingOptions: options}, media)
		if err != nil {
			return "", err
		}
		if err := tx.Table("collection_items").Create(map[string]any{
			"owner_id": owner, "collection_id": group.CollectionID, "video_id": video,
			"position": group.FirstPosition + uint64(item.Ordinal) - 1,
		}).Error; err != nil {
			return "", err
		}
		if err := tx.Table("collections").Where("owner_id = ? AND id = ?", owner, group.CollectionID).
			UpdateColumn("revision", gorm.Expr("revision + 1")).Error; err != nil {
			return "", err
		}
		return id, tx.Table("import_items").Where("id = ? AND status = ?", id, awaitingUpload).
			Updates(map[string]any{"version_id": version, "status": queued, "error_code": nil}).Error
	})
	if err != nil {
		return Item{}, err
	}
	return r.item(ctx, owner, batch, id)
}

func (r *Repository) confirmVideo(ctx context.Context, owner string, selection Selection, request action, media inspection) (Video, error) {
	id, err := r.write(ctx, owner, request, func(tx *gorm.DB) (string, error) {
		upload, err := lockedUpload(tx, owner, selection.UploadID)
		if err != nil {
			return "", err
		}
		var count int64
		if err := tx.Table("import_items").Where("upload_id = ?", upload.ID).Count(&count).Error; err != nil {
			return "", err
		}
		if count != 0 {
			return "", ErrUploadClaimed
		}
		if upload.ConfirmedVideoID != nil {
			return matchConfirmed(tx, upload, selection)
		}
		if err := uploadUsable(upload, selection.SourceKind); err != nil {
			return "", err
		}
		if media.Err != nil {
			return "", media.Err
		}
		video, _, err := acceptSource(tx, upload, selection, media)
		return video, err
	})
	if err != nil {
		return Video{}, err
	}
	return r.video(ctx, owner, id)
}

func (r *Repository) video(ctx context.Context, owner, id string) (Video, error) {
	var video Video
	db := r.db.WithContext(ctx)
	err := db.Table("videos").Where("owner_id = ? AND id = ? AND deleted_at IS NULL", owner, id).Take(&video).Error
	if err != nil {
		return Video{}, found(err)
	}
	video.Capabilities = []string{}
	video.TaskIDs = []string{}
	video.Status = queued
	if video.ActiveVersionID != nil {
		video.Status = "ready"
		return video, nil
	}
	var current struct{ ID, Status string }
	if err := db.Table("processing_tasks AS t").Select("t.id, t.status").
		Joins("JOIN video_versions AS vv ON vv.id = t.version_id AND vv.video_id = ? AND vv.revision = 1", id).
		Where("t.owner_id = ? AND t.stage = ?", owner, tasks.StagePrepare).Scan(&current).Error; err != nil {
		return Video{}, err
	}
	if current.ID != "" {
		video.TaskIDs = append(video.TaskIDs, current.ID)
	}
	switch current.Status {
	case "succeeded":
		video.Status = "processing"
	case "":
	default:
		video.Status = current.Status
	}
	return video, nil
}

func unclaimed(tx *gorm.DB, upload uploadRow) error {
	if upload.ConfirmedVideoID != nil {
		return ErrUploadClaimed
	}
	var count int64
	if err := tx.Table("import_items").Where("upload_id = ?", upload.ID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return ErrUploadClaimed
	}
	return nil
}

func loadBatch(db *gorm.DB, owner, id string) (batchRow, error) {
	var batch batchRow
	err := db.Table("import_batches").Where("owner_id = ? AND id = ?", owner, id).Take(&batch).Error
	return batch, found(err)
}

func itemsQuery(db *gorm.DB, owner, batch string) *gorm.DB {
	return db.Table("import_items AS i").Select("i.*, s.video_id").
		Joins("LEFT JOIN video_version_sources AS s ON s.version_id = i.version_id").
		Where("i.owner_id = ? AND i.batch_id = ?", owner, batch)
}

func itemResponses(tx *gorm.DB, owner string, rows []itemRow) ([]Item, error) {
	items := make([]Item, 0, len(rows))
	var versions []string
	for _, row := range rows {
		if row.VersionID != nil {
			versions = append(versions, *row.VersionID)
		}
	}
	tasksByVersion := make(map[string][]string)
	if len(versions) > 0 {
		var tasks []struct{ ID, VersionID string }
		err := tx.Table("processing_tasks").Select("id, version_id").Where("owner_id = ? AND version_id IN ?", owner, versions).
			Order("stage, id").Find(&tasks).Error
		if err != nil {
			return nil, err
		}
		for _, task := range tasks {
			tasksByVersion[task.VersionID] = append(tasksByVersion[task.VersionID], task.ID)
		}
	}
	for _, row := range rows {
		item := Item{
			ID: row.ID, Selection: Selection{UploadID: row.UploadID, Title: row.Title, SourceKind: row.SourceKind},
			Ordinal: row.Ordinal, Status: row.Status, VideoID: row.VideoID, VersionID: row.VersionID, ErrorCode: row.ErrorCode,
			TaskIDs: []string{},
		}
		if err := json.Unmarshal(row.ProcessingOptions, &item.ProcessingOptions); err != nil {
			return nil, err
		}
		if row.VersionID != nil {
			item.TaskIDs = append(item.TaskIDs, tasksByVersion[*row.VersionID]...)
		}
		items = append(items, item)
	}
	return items, nil
}

func matchConfirmed(tx *gorm.DB, upload uploadRow, selection Selection) (string, error) {
	var existing struct {
		Title, SourceKind string
		ProcessingConfig  []byte
	}
	err := tx.Table("videos AS v").Select("v.title, v.source_kind, vv.processing_config").
		Joins("JOIN video_versions AS vv ON vv.video_id = v.id AND vv.revision = 1").
		Where("v.owner_id = ? AND v.id = ? AND v.deleted_at IS NULL", upload.OwnerID, *upload.ConfirmedVideoID).
		Take(&existing).Error
	if err != nil {
		return "", found(err)
	}
	var config processingConfig
	if err := json.Unmarshal(existing.ProcessingConfig, &config); err != nil {
		return "", err
	}
	if existing.Title != selection.Title || existing.SourceKind != selection.SourceKind ||
		!slices.Equal(config.ProcessingOptions, selection.ProcessingOptions) {
		return "", ErrUploadClaimed
	}
	return *upload.ConfirmedVideoID, nil
}

func acceptSource(tx *gorm.DB, upload uploadRow, input Selection, media inspection) (string, string, error) {
	if media.Duration <= 0 {
		return "", "", ErrInvalidMedia
	}
	video, version := uuid.NewString(), uuid.NewString()
	key := storage.SourceKey(upload.ID)
	digest := hex.EncodeToString(upload.ContentSHA256)
	config, _ := json.Marshal(processingConfig{
		Revision: 1, ContentType: upload.ContentType, ProcessingOptions: input.ProcessingOptions,
	})
	if err := tx.Table("videos").Create(map[string]any{
		"id": video, "owner_id": upload.OwnerID, "title": input.Title, "source_kind": input.SourceKind, "original_object_key": key,
	}).Error; err != nil {
		return "", "", err
	}
	if err := tx.Table("video_versions").Create(map[string]any{
		"id": version, "video_id": video, "revision": 1, "duration_ms": media.Duration,
		"content_sha256": digest, "processing_config": string(config),
	}).Error; err != nil {
		return "", "", err
	}
	if media.Video != nil {
		metadata, err := json.Marshal(media.Video)
		if err != nil {
			return "", "", err
		}
		if err := tx.Table("artifacts").Create(map[string]any{
			"id": uuid.NewString(), "version_id": version, "kind": "source_media", "logical_key": "original",
			"object_key": key, "sha256": digest, "metadata": string(metadata),
		}).Error; err != nil {
			return "", "", err
		}
	}
	confirmed := tx.Table("upload_intents").Where("id = ? AND owner_id = ? AND confirmed_video_id IS NULL", upload.ID, upload.OwnerID).
		Updates(map[string]any{"confirmed_video_id": video, "source_object_key": key})
	if confirmed.Error != nil {
		return "", "", confirmed.Error
	}
	if confirmed.RowsAffected != 1 {
		return "", "", ErrUploadClaimed
	}
	if err := tx.Table("video_version_sources").Create(map[string]any{
		"version_id": version, "video_id": video, "owner_id": upload.OwnerID, "upload_id": upload.ID,
	}).Error; err != nil {
		return "", "", err
	}
	if err := tasks.CreateInitial(tx, upload.OwnerID, version, idempotency.Digest(config)); err != nil {
		return "", "", err
	}
	return video, version, nil
}

func found(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}
