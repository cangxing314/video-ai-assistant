package ingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const PlaybackDataPath = "/api/v1/playback-data"

const playbackLifetime = 15 * time.Minute

type Playback struct {
	VersionID string    `json:"version_id"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

type playbackSource struct {
	VersionID, ObjectKey, Digest string
	DurationMS                   int64
}

func (s *Service) IssuePlayback(ctx context.Context, owner, video string) (Playback, error) {
	return s.IssueVersionPlayback(ctx, owner, video, "")
}

func (s *Service) IssueVersionPlayback(ctx context.Context, owner, video, version string) (Playback, error) {
	source, err := playbackQuery(s.repo.db.WithContext(ctx), owner, video, version)
	if err != nil {
		return Playback{}, err
	}
	expires := time.Now().UTC().Truncate(time.Second).Add(playbackLifetime)
	payload := strings.Join([]string{owner, source.VersionID, strconv.FormatInt(expires.Unix(), 10)}, ".")
	if version != "" {
		payload += ".pinned"
	}
	grant := payload + "." + hex.EncodeToString(s.signPlayback(video, payload))
	return Playback{
		VersionID: source.VersionID, ExpiresAt: expires,
		URL: PlaybackDataPath + "/" + video + "?grant=" + url.QueryEscape(grant),
	}, nil
}

func (s *Service) OpenPlayback(ctx context.Context, video, grant string) (*os.File, string, error) {
	if len(grant) > 160 {
		return nil, "", ErrNotFound
	}
	// The owner and version are carried in the grant because native video requests cannot set a bearer header.
	parts := strings.Split(grant, ".")
	if (len(parts) != 4 && (len(parts) != 5 || parts[3] != "pinned")) ||
		uuid.Validate(parts[0]) != nil || uuid.Validate(parts[1]) != nil {
		return nil, "", ErrNotFound
	}
	owner, version := parts[0], parts[1]
	expires, timeErr := strconv.ParseInt(parts[2], 10, 64)
	signature := len(parts) - 1
	provided, signatureErr := hex.DecodeString(parts[signature])
	if timeErr != nil || signatureErr != nil || expires <= time.Now().Unix() ||
		!hmac.Equal(provided, s.signPlayback(video, strings.Join(parts[:signature], "."))) {
		return nil, "", ErrNotFound
	}
	pinned := ""
	if len(parts) == 5 {
		pinned = version
	}
	source, err := playbackQuery(s.repo.db.WithContext(ctx), owner, video, pinned)
	if err != nil {
		return nil, "", err
	}
	if source.VersionID != version {
		return nil, "", ErrNotFound
	}
	file, err := s.files.OpenSource(source.ObjectKey)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", ErrNotFound
	}
	return file, source.Digest, err
}

func (s *Service) signPlayback(video, payload string) []byte {
	mac := hmac.New(sha256.New, s.playbackKey[:])
	_, _ = mac.Write([]byte(video + "." + payload))
	return mac.Sum(nil)
}

func readPlaybackSource(db *gorm.DB, owner, video string) (playbackSource, error) {
	return playbackQuery(db, owner, video, "")
}

func (r *Repository) playbackSource(ctx context.Context, owner, video string) (playbackSource, error) {
	return readPlaybackSource(r.db.WithContext(ctx), owner, video)
}

func playbackQuery(db *gorm.DB, owner, video, version string) (playbackSource, error) {
	var source playbackSource
	query := db.Table("videos AS v")
	if version == "" {
		query = query.Joins("JOIN " + visibleVersionJoin)
	} else {
		query = query.Joins("JOIN video_versions AS vv ON vv.video_id = v.id AND vv.id = ?", version)
	}
	err := query.
		Select("vv.id AS version_id, u.source_object_key AS object_key, vv.content_sha256 AS digest, COALESCE(vv.duration_ms, 0) AS duration_ms").
		Joins("JOIN users AS o ON o.id = v.owner_id AND o.status = 'active'").
		Joins("JOIN video_version_sources AS s ON s.version_id = vv.id AND s.owner_id = v.owner_id AND s.video_id = v.id").
		Joins("JOIN upload_intents AS u ON u.id = s.upload_id AND u.owner_id = s.owner_id AND u.confirmed_video_id = v.id").
		Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL AND u.content_type = ? AND u.source_object_key IS NOT NULL",
			video, owner, mimeMP4).Take(&source).Error
	return source, found(err)
}
