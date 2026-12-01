package ingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"videoassistant/backend/internal/transcript"
)

type TranscriptPage struct {
	VersionID  string              `json:"version_id"`
	Items      []TranscriptSegment `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

type TranscriptSegment struct {
	ID      string `json:"id"`
	Ordinal uint32 `json:"ordinal"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

func (s *Service) ListTranscript(ctx context.Context, owner, video, cursor, keyword string, limit int) (TranscriptPage, error) {
	if limit < 1 || limit > 100 {
		return TranscriptPage{}, InvalidInput("limit must be between 1 and 100")
	}
	if !utf8.ValidString(keyword) || utf8.RuneCountInString(keyword) > 120 {
		return TranscriptPage{}, InvalidInput("q must be valid UTF-8 and at most 120 characters")
	}
	keyword = strings.TrimSpace(keyword)
	expectedVersion, firstOrdinal, err := s.parseTranscriptCursor(owner, video, cursor, keyword)
	if err != nil {
		return TranscriptPage{}, err
	}
	versionID, segments, err := s.repo.transcriptPage(ctx, owner, video, expectedVersion, keyword, firstOrdinal, limit+1)
	if err != nil {
		return TranscriptPage{}, err
	}
	page := TranscriptPage{VersionID: versionID}
	if len(segments) > limit {
		// 多查一条，用下一页第一条的序号续读，避免扫描之前的正文。
		payload := fmt.Sprintf("%s.%d", versionID, segments[limit].Ordinal)
		next := payload + "." + base64.RawURLEncoding.EncodeToString(s.signTranscriptCursor(owner, video, payload, keyword))
		page.NextCursor = &next
		segments = segments[:limit]
	}
	page.Items = make([]TranscriptSegment, 0, len(segments))
	for _, segment := range segments {
		page.Items = append(page.Items, TranscriptSegment{
			ID: segment.ID, Ordinal: segment.Ordinal, StartMS: segment.StartMS, EndMS: segment.EndMS, Text: segment.Text,
		})
	}
	return page, nil
}

func (r *Repository) transcriptPage(ctx context.Context, owner, video, expectedVersion, keyword string, firstOrdinal uint32, limit int) (string, []transcript.Segment, error) {
	db, err := r.db.DB()
	if err != nil {
		return "", nil, err
	}
	// 同一个读快照确定版本并读取片段，期间发生版本切换也能得到一致的一页。
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()

	var version string
	err = tx.QueryRowContext(ctx, `SELECT vv.id FROM videos AS v JOIN `+visibleVersionJoin+`
		JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'
		WHERE v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL`, video, owner).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}
	if expectedVersion != "" && expectedVersion != version {
		return "", nil, ErrVersionChanged
	}
	segments, err := transcript.ReadPage(ctx, tx, owner, version, keyword, firstOrdinal, limit)
	return version, segments, err
}

func (s *Service) parseTranscriptCursor(owner, video, value, keyword string) (string, uint32, error) {
	if value == "" {
		return "", 0, nil
	}
	invalid := InvalidInput("invalid transcript cursor for this video, account, or keyword")
	if len(value) > 128 {
		return "", 0, invalid
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 || len(parts[0]) != 36 {
		return "", 0, invalid
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil || !hmac.Equal(signature, s.signTranscriptCursor(owner, video, parts[0]+"."+parts[1], keyword)) {
		return "", 0, invalid
	}
	ordinal, err := strconv.ParseUint(parts[1], 10, 32)
	if err != nil {
		return "", 0, invalid
	}
	return parts[0], uint32(ordinal), nil
}

func (s *Service) signTranscriptCursor(owner, video, payload, keyword string) []byte {
	mac := hmac.New(sha256.New, s.transcriptCursorKey[:])
	_, _ = fmt.Fprintf(mac, "%s\x00%s\x00%s", owner, video, payload)
	if keyword != "" {
		_, _ = fmt.Fprintf(mac, "\x00%s", keyword)
	}
	return mac.Sum(nil)
}
