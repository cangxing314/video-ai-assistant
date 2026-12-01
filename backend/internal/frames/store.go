package frames

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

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

// Save must be called while holding the video's version lock. Repeated
// capture of the same presentation timestamp reuses the original image.
func Save(ctx context.Context, tx Transaction, files *storage.Local, version string, sample Sample) (Frame, error) {
	frame := Frame{VersionID: version, TimestampUS: sample.TimestampUS}
	err := tx.QueryRowContext(ctx, `SELECT id, sha256, width, height FROM video_frames
		WHERE version_id = ? AND timestamp_us = ? FOR UPDATE`, version, sample.TimestampUS).
		Scan(&frame.ID, &frame.SHA256, &frame.Width, &frame.Height)
	if err == nil {
		return frame, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Frame{}, err
	}
	frame.ID = uuid.NewString()
	frame.SHA256 = fmt.Sprintf("%x", sha256.Sum256(sample.JPEG))
	frame.Width, frame.Height = sample.Width, sample.Height
	if err := files.StoreFrame(ctx, frame.SHA256, sample.JPEG); err != nil {
		return Frame{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO video_frames
		(id, version_id, timestamp_us, sha256, width, height) VALUES (?, ?, ?, ?, ?, ?)`,
		frame.ID, version, frame.TimestampUS, frame.SHA256, frame.Width, frame.Height)
	return frame, err
}
