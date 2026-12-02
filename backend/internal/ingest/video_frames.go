package ingest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/idempotency"
)

type FramePage struct {
	VersionID string         `json:"version_id"`
	Items     []frames.Frame `json:"items"`
}

func (s *Service) CaptureFrame(ctx context.Context, owner, video, version string, atMS int64) (frames.Frame, error) {
	source, err := s.repo.playbackSource(ctx, owner, video)
	if err != nil {
		return frames.Frame{}, err
	}
	if source.VersionID != version {
		return frames.Frame{}, ErrVersionChanged
	}
	if atMS < 0 || atMS >= source.DurationMS {
		return frames.Frame{}, InvalidInput("at_ms must be within the source duration")
	}
	select {
	case <-ctx.Done():
		return frames.Frame{}, ctx.Err()
	case s.frameSlots <- struct{}{}:
		defer func() { <-s.frameSlots }()
	}
	file, err := s.files.OpenSource(source.ObjectKey)
	if errors.Is(err, os.ErrNotExist) {
		return frames.Frame{}, ErrNotFound
	}
	if err != nil {
		return frames.Frame{}, err
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		return frames.Frame{}, err
	}
	sample, err := s.frameExtractor.Capture(ctx, path, atMS)
	if err != nil {
		return frames.Frame{}, err
	}
	prepared := frames.Prepare(sample)
	var frame frames.Frame
	err = s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return found(err)
		}
		current, err := readPlaybackSource(tx.Clauses(clause.Locking{Strength: "UPDATE"}), owner, video)
		if err != nil {
			return err
		}
		if current != source {
			return ErrVersionChanged
		}
		if err := frames.LockObjects(ctx, tx.Statement.ConnPool, prepared.SHA256); err != nil {
			return err
		}
		frame, err = frames.Publish(ctx, tx.Statement.ConnPool, s.files, version, prepared)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	return frame, err
}

func (s *Service) ListFrames(ctx context.Context, owner, video string) (FramePage, error) {
	var page FramePage
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		source, err := readPlaybackSource(tx, owner, video)
		if err != nil {
			return err
		}
		page.VersionID = source.VersionID
		page.Items = make([]frames.Frame, 0)
		return tx.Table("video_frames").Where("version_id = ?", source.VersionID).
			Order("created_at DESC, id DESC").Limit(20).Find(&page.Items).Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return page, err
}

func (s *Service) OpenFrame(ctx context.Context, owner, video, frame string) (*os.File, string, error) {
	record, err := s.repo.authorizedFrame(ctx, owner, video, frame)
	if err != nil {
		return nil, "", err
	}
	return s.openFrameObject(record.SHA256)
}

func (s *Service) openFrameObject(digest string) (*os.File, string, error) {
	file, err := s.files.OpenFrame(digest)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", ErrNotFound
	}
	return file, digest, err
}

func (s *Service) GetChapterFrames(ctx context.Context, owner, video string) (frames.ChapterSelections, error) {
	var row struct {
		VersionID, Generator string
		Items                []byte
	}
	err := s.repo.db.WithContext(ctx).Table("videos AS v").Select("vv.id AS version_id, c.generator, c.items").
		Joins("JOIN "+visibleVersionJoin).
		Joins("JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'").
		Joins("JOIN video_chapter_selections AS c ON c.version_id = vv.id").
		Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", video, owner).Take(&row).Error
	if err != nil {
		return frames.ChapterSelections{}, found(err)
	}
	result := frames.ChapterSelections{VersionID: row.VersionID, Generator: row.Generator}
	err = json.Unmarshal(row.Items, &result.Items)
	return result, err
}

func (r *Repository) authorizedFrame(ctx context.Context, owner, video, frame string) (frames.Frame, error) {
	return readAuthorizedFrame(r.db.WithContext(ctx), owner, video, frame)
}

func readAuthorizedFrame(db *gorm.DB, owner, video, frame string) (frames.Frame, error) {
	return readFrameInVersion(ownedCurrentVersion(db, owner, video), frame)
}

func readFrameInVersion(query *gorm.DB, frame string) (frames.Frame, error) {
	var record frames.Frame
	err := query.Select("f.*").
		Joins("JOIN video_frames AS f ON f.version_id = vv.id").
		Where("f.id = ?", frame).
		Take(&record).Error
	return record, found(err)
}
