package ingest

import (
	"errors"
	"time"
)

const (
	mimeMP4    = "video/mp4"
	mimeSRT    = "application/x-subrip"
	mimeVTT    = "text/vtt"
	batchLimit = 10

	awaitingUpload = "awaiting_upload"
	queued         = "queued"
	failed         = "failed"

	uploadScope  = "upload.create"
	videoScope   = "video.confirm"
	batchScope   = "imports.create"
	batchConfirm = "imports.confirm.batch"
	itemConfirm  = "imports.confirm.item"
	batchChild   = "imports.confirm.batch.item"
)

var (
	ErrNotFound       = errors.New("resource not found")
	ErrUploadExpired  = errors.New("upload authorization has expired")
	ErrUploadClaimed  = errors.New("upload already belongs to another import or confirmation")
	ErrInvalidMedia   = errors.New("unsupported or invalid media")
	ErrMediaTooLong   = errors.New("media exceeds the configured duration limit")
	ErrWrongMediaType = errors.New("Content-Type must match the upload authorization")
)

type InvalidInput string

func (e InvalidInput) Error() string { return string(e) }

type UploadRequest struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	SHA256      string `json:"sha256"`
}

type Upload struct {
	ID        string            `json:"id"`
	URL       string            `json:"upload_url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
}

type Selection struct {
	UploadID          string   `json:"upload_id"`
	Title             string   `json:"title"`
	SourceKind        string   `json:"source_kind"`
	ProcessingOptions []string `json:"processing_options"`
}

type Video struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	SourceKind      string   `json:"source_kind"`
	ActiveVersionID *string  `json:"active_version_id"`
	Status          string   `json:"status" gorm:"-"`
	Capabilities    []string `json:"capabilities" gorm:"-"`
	TaskIDs         []string `json:"task_ids" gorm:"-"`
}

type Item struct {
	ID string `json:"id"`
	Selection
	Ordinal   int      `json:"ordinal"`
	Status    string   `json:"status"`
	VideoID   *string  `json:"video_id"`
	VersionID *string  `json:"version_id"`
	TaskIDs   []string `json:"task_ids"`
	ErrorCode *string  `json:"error_code"`
}

type Batch struct {
	ID           string         `json:"id"`
	CollectionID string         `json:"collection_id"`
	Items        []Item         `json:"items"`
	Counts       map[string]int `json:"counts"`
}

type uploadRow struct {
	ID               string
	OwnerID          string
	StagingObjectKey string
	ContentType      string
	SizeBytes        int64
	ContentSHA256    []byte `gorm:"column:content_sha256"`
	ExpiresAt        time.Time
	ConfirmedVideoID *string
}

type batchRow struct {
	ID            string
	OwnerID       string
	CollectionID  string
	FirstPosition uint64
}

type itemRow struct {
	ID                string
	UploadID          string
	Title             string
	SourceKind        string
	ProcessingOptions []byte
	Ordinal           int
	Status            string
	VideoID           *string
	VersionID         *string
	ErrorCode         *string
}

type action struct {
	scope  string
	key    string
	digest string
}

type inspection struct {
	Duration int64
	Video    *videoMetadata
	Err      error
}

type processingConfig struct {
	Revision          int      `json:"revision"`
	ContentType       string   `json:"content_type"`
	ProcessingOptions []string `json:"processing_options"`
}
