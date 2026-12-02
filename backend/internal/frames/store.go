package frames

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"videoassistant/backend/internal/storage"
)

type Frame struct {
	ID          string `json:"id"`
	VersionID   string `json:"version_id"`
	TimestampUS int64  `json:"timestamp_us"`
	SHA256      string `json:"sha256"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
}

type Transaction interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type Prepared struct {
	TimestampUS   int64
	SHA256        string
	Width, Height int
	jpeg          []byte
}

func Prepare(sample Sample) Prepared {
	return Prepared{TimestampUS: sample.TimestampUS, SHA256: fmt.Sprintf("%x", sha256.Sum256(sample.JPEG)),
		Width: sample.Width, Height: sample.Height, jpeg: sample.JPEG}
}

func LockObjects(ctx context.Context, tx Transaction, digests ...string) error {
	slices.Sort(digests)
	for _, digest := range slices.Compact(digests) {
		_, err := tx.ExecContext(ctx, `INSERT INTO frame_object_locks (sha256) VALUES (?)
			ON DUPLICATE KEY UPDATE sha256 = frame_object_locks.sha256`, digest)
		if err != nil {
			return err
		}
	}
	return nil
}

// Publish must be called while holding the version and frame object locks. Repeated
// capture of the same presentation timestamp reuses the original image.
func Publish(ctx context.Context, tx Transaction, files *storage.Local, version string, prepared Prepared) (Frame, error) {
	frame := Frame{VersionID: version, TimestampUS: prepared.TimestampUS}
	err := tx.QueryRowContext(ctx, `SELECT id, sha256, width, height FROM video_frames
		WHERE version_id = ? AND timestamp_us = ? FOR UPDATE`, version, frame.TimestampUS).
		Scan(&frame.ID, &frame.SHA256, &frame.Width, &frame.Height)
	if err == nil {
		return frame, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Frame{}, err
	}
	frame.ID = uuid.NewString()
	frame.SHA256 = prepared.SHA256
	frame.Width, frame.Height = prepared.Width, prepared.Height
	_, err = tx.ExecContext(ctx, `INSERT INTO video_frames
		(id, version_id, timestamp_us, sha256, width, height) VALUES (?, ?, ?, ?, ?, ?)`,
		frame.ID, version, frame.TimestampUS, frame.SHA256, frame.Width, frame.Height)
	if err == nil {
		err = files.StoreFrame(ctx, prepared.SHA256, prepared.jpeg)
	}
	return frame, err
}
