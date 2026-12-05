package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/paging"
)

type LinkImportInput struct {
	URL               string   `json:"url"`
	ProcessingOptions []string `json:"processing_options"`
}

type LinkImport struct {
	ID        string    `json:"id"`
	SourceURL string    `json:"source_url"`
	Status    string    `json:"status"`
	Title     *string   `json:"title"`
	VideoID   *string   `json:"video_id"`
	ErrorCode *string   `json:"error_code"`
	CreatedAt time.Time `json:"created_at"`
}

type LinkImportPage struct {
	paging.Page[LinkImport]
	Enabled bool `json:"enabled"`
}

func (s *Service) ListLinkImports(ctx context.Context, owner, before string, limit int) (LinkImportPage, error) {
	page, err := paging.Recent(s.repo.linkImports(ctx, owner), "link_imports", "l", owner, before, limit,
		func(link LinkImport) string { return link.ID })
	return LinkImportPage{Page: page, Enabled: s.linkDownloader != nil}, err
}

func (r *Repository) linkImports(ctx context.Context, owner string) *gorm.DB {
	return r.db.WithContext(ctx).Table("link_imports AS l").
		Select(`l.id, l.source_url, l.title, l.created_at, v.id AS video_id,
			IF(l.status = 'downloading' AND l.deadline_at <= UTC_TIMESTAMP(6), 'failed', l.status) AS status,
			IF(l.status = 'downloading' AND l.deadline_at <= UTC_TIMESTAMP(6), 'LINK_INTERRUPTED', l.error_code) AS error_code`).
		Joins("LEFT JOIN videos AS v ON v.id = l.video_id AND v.owner_id = l.owner_id AND v.deleted_at IS NULL").
		Where("l.owner_id = ?", owner)
}

func (s *Service) ImportVideoLink(ctx context.Context, owner, key string, input LinkImportInput) (LinkImport, error) {
	source, fallback, platform, err := videoLink(input.URL)
	if err != nil {
		return LinkImport{}, err
	}
	options, err := normalizeOptions(input.ProcessingOptions)
	if err != nil {
		return LinkImport{}, err
	}
	request, err := requestAction("imports."+platform, key, LinkImportInput{URL: source, ProcessingOptions: options})
	if err != nil {
		return LinkImport{}, err
	}
	candidate := uuid.NewString()
	id, err := s.repo.write(ctx, owner, request, func(tx *gorm.DB) (string, error) {
		return candidate, tx.Table("link_imports").Create(map[string]any{
			"id": candidate, "owner_id": owner, "source_url": source, "status": "downloading",
			"deadline_at": time.Now().UTC().Add(linkDownloadTimeout + 5*time.Second),
		}).Error
	})
	if err != nil {
		return LinkImport{}, err
	}
	if id == candidate {
		download, cancel := context.WithTimeout(ctx, linkDownloadTimeout)
		selection := Selection{Title: fallback, SourceKind: "video", ProcessingOptions: options}
		err = s.downloadLink(download, owner, id, source, selection)
		if err != nil && download.Err() != nil {
			err = classifyDownload(download, err, "")
		}
		cancel()
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err != nil {
			code := ErrorCode(err)
			var failure LinkFailure
			if errors.As(err, &failure) {
				code = string(failure)
			}
			if code == "" {
				code = "LINK_IMPORT_FAILED"
			}
			if err := s.repo.db.WithContext(ctx).Table("link_imports").Where("id = ? AND owner_id = ? AND status = 'downloading'", id, owner).
				Updates(map[string]any{"status": "failed", "error_code": code, "finished_at": time.Now().UTC()}).Error; err != nil {
				return LinkImport{}, err
			}
		}
	}
	var result LinkImport
	err = s.repo.linkImports(ctx, owner).Where("l.id = ?", id).Take(&result).Error
	return result, found(err)
}

func (s *Service) downloadLink(ctx context.Context, owner, id, source string, selection Selection) error {
	if s.linkDownloader == nil {
		return LinkFailure("LINK_IMPORT_DISABLED")
	}
	select {
	case s.linkSlot <- struct{}{}:
		defer func() { <-s.linkSlot }()
	default:
		return LinkFailure("LINK_IMPORT_BUSY")
	}
	dir, err := os.MkdirTemp("", "video-bilibili-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	target := filepath.Join(dir, "video.mp4")
	title, err := s.linkDownloader.Download(ctx, source, target, s.maxBytes, s.maxDurationMS)
	if err != nil {
		return err
	}
	if title = strings.TrimSpace(title); title != "" {
		runes := []rune(title)
		selection.Title = string(runes[:min(len(runes), 255)])
	}
	file, err := os.Open(target)
	if errors.Is(err, os.ErrNotExist) {
		return LinkFailure("LINK_DOWNLOAD_FAILED")
	}
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, s.maxBytes+1))
	if err != nil {
		return err
	}
	if size > s.maxBytes {
		return LinkFailure("LINK_TOO_LARGE")
	}
	if size == 0 {
		return ErrInvalidMedia
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	upload, err := s.CreateUpload(ctx, owner, id, UploadRequest{
		Filename: "bilibili.mp4", ContentType: mimeMP4, SizeBytes: size, SHA256: hex.EncodeToString(hash.Sum(nil)),
	})
	if err != nil {
		return err
	}
	selection.UploadID = upload.ID
	row, err := s.repo.upload(ctx, owner, upload.ID)
	if err != nil {
		return err
	}
	if err := s.files.Stage(ctx, row.StagingObjectKey, file, size, hash.Sum(nil), nil); err != nil {
		return err
	}
	media, err := s.inspect(ctx, row, selection.SourceKind)
	if err != nil {
		return err
	}
	if media.Err != nil {
		return media.Err
	}
	return s.repo.acceptLink(ctx, owner, id, selection, media)
}

func (r *Repository) acceptLink(ctx context.Context, owner, id string, selection Selection, media inspection) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return err
		}
		upload, err := lockedUpload(tx, owner, selection.UploadID)
		if err != nil {
			return err
		}
		if err := unclaimed(tx, upload); err != nil {
			return err
		}
		video, _, err := acceptSource(tx, upload, selection, media)
		if err != nil {
			return err
		}
		result := tx.Table("link_imports").Where("id = ? AND owner_id = ? AND status = 'downloading' AND deadline_at > UTC_TIMESTAMP(6)", id, owner).
			Updates(map[string]any{"video_id": video, "title": selection.Title, "status": "succeeded", "finished_at": time.Now().UTC()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return LinkFailure("LINK_INTERRUPTED")
		}
		return nil
	})
}
