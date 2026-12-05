package ingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/vision"
)

const UploadDataPath = "/api/v1/upload-data"

type Service struct {
	repo                *Repository
	files               *storage.Local
	publicURL           string
	probeBinary         string
	maxBytes            int64
	maxDurationMS       int64
	signingKey          [sha256.Size]byte
	transcriptCursorKey [sha256.Size]byte
	playbackKey         [sha256.Size]byte
	ioSlots             chan struct{}
	frameExtractor      frames.Extractor
	visionClient        *vision.Client
	frameSlots          chan struct{}
	linkDownloader      LinkDownloader
	linkSlot            chan struct{}
}

type Config struct {
	PublicURL      string
	ProbeBinary    string
	FFmpegBinary   string
	VisionClient   *vision.Client
	MaxBytes       int64
	MaxDurationMS  int64
	SigningKey     []byte
	LinkDownloader LinkDownloader
}

func NewService(repo *Repository, files *storage.Local, config Config) *Service {
	key := sha256.Sum256(append([]byte("video-assistant/upload-url/v1\x00"), config.SigningKey...))
	cursorKey := sha256.Sum256(append([]byte("video-assistant/transcript-cursor/v1\x00"), config.SigningKey...))
	playbackKey := sha256.Sum256(append([]byte("video-assistant/playback-url/v1\x00"), config.SigningKey...))
	return &Service{
		repo: repo, files: files, publicURL: strings.TrimSuffix(config.PublicURL, "/"),
		probeBinary: config.ProbeBinary, maxBytes: config.MaxBytes, maxDurationMS: config.MaxDurationMS,
		signingKey: key, transcriptCursorKey: cursorKey, playbackKey: playbackKey, ioSlots: make(chan struct{}, 4),
		frameExtractor: frames.NewExtractor(config.FFmpegBinary), frameSlots: make(chan struct{}, 2),
		visionClient:   config.VisionClient,
		linkDownloader: config.LinkDownloader, linkSlot: make(chan struct{}, 1),
	}
}

func (s *Service) WorkspaceOrigin() string { return s.publicURL }

func (s *Service) CreateUpload(ctx context.Context, owner, key string, body UploadRequest) (Upload, error) {
	body.Filename = strings.TrimSpace(body.Filename)
	if n := utf8.RuneCountInString(body.Filename); n < 1 || n > 255 {
		return Upload{}, InvalidInput("filename must contain 1 to 255 characters")
	}
	digest, err := hex.DecodeString(body.SHA256)
	if err != nil || len(digest) != sha256.Size || strings.ToLower(body.SHA256) != body.SHA256 {
		return Upload{}, InvalidInput("sha256 must be 64 lowercase hexadecimal characters")
	}
	if body.ContentType != mimeMP4 && body.ContentType != mimeSRT && body.ContentType != mimeVTT {
		return Upload{}, ErrWrongMediaType
	}
	limit := s.maxBytes
	if body.ContentType != mimeMP4 {
		limit = min(limit, 10<<20)
	}
	if body.SizeBytes <= 0 || body.SizeBytes > limit {
		return Upload{}, InvalidInput("size_bytes is outside the allowed range for this media")
	}
	request, err := requestAction(uploadScope, key, body)
	if err != nil {
		return Upload{}, err
	}
	expires := time.Now().UTC().Truncate(time.Second).Add(30 * time.Minute)
	row, err := s.repo.createUpload(ctx, owner, body, digest, expires, request)
	if err != nil {
		return Upload{}, err
	}
	return s.uploadGrant(row), nil
}

func (s *Service) ResumeUpload(ctx context.Context, owner, id string) (Upload, error) {
	row, err := s.repo.upload(ctx, owner, id)
	if err != nil {
		return Upload{}, err
	}
	if row.ConfirmedVideoID != nil {
		return Upload{}, ErrUploadClaimed
	}
	if !time.Now().Before(row.ExpiresAt) {
		return Upload{}, ErrUploadExpired
	}
	return s.uploadGrant(row), nil
}

func (s *Service) uploadGrant(row uploadRow) Upload {
	return Upload{
		ID: row.ID, ExpiresAt: row.ExpiresAt, Headers: map[string]string{"Content-Type": row.ContentType},
		URL: s.publicURL + UploadDataPath + "/" + row.ID + "?signature=" + hex.EncodeToString(s.sign(row)),
	}
}

func (s *Service) PutUpload(ctx context.Context, id, signature, contentType string, contentLength int64, body io.Reader) error {
	provided, err := hex.DecodeString(signature)
	if err != nil || len(provided) != sha256.Size {
		return ErrNotFound
	}
	row, err := s.repo.upload(ctx, "", id)
	if err != nil {
		return err
	}
	if !hmac.Equal(provided, s.sign(row)) {
		return ErrNotFound
	}
	if !time.Now().Before(row.ExpiresAt) {
		return ErrUploadExpired
	}
	contentType, _, err = mime.ParseMediaType(contentType)
	if err != nil || contentType != row.ContentType {
		return ErrWrongMediaType
	}
	if contentLength >= 0 && contentLength != row.SizeBytes {
		return storage.ErrSizeMismatch
	}
	release, err := s.ioSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	return s.files.Stage(ctx, row.StagingObjectKey, body, row.SizeBytes, row.ContentSHA256, func(publish func() error) error {
		return s.repo.publishStagedUpload(ctx, row, publish)
	})
}

func (s *Service) CreateBatch(ctx context.Context, owner, collection, key string, inputs []Selection) (Batch, error) {
	if len(inputs) < 1 || len(inputs) > batchLimit {
		return Batch{}, InvalidInput("a batch must contain 1 to 10 items")
	}
	seen := make(map[string]bool)
	selections := make([]Selection, 0, len(inputs))
	for _, input := range inputs {
		selection, err := normalizedSelection(input, false)
		if err != nil {
			return Batch{}, err
		}
		if seen[selection.UploadID] {
			return Batch{}, ErrUploadClaimed
		}
		seen[selection.UploadID] = true
		selections = append(selections, selection)
	}
	request, err := requestAction(batchScope, key, struct {
		Collection string
		Items      []Selection
	}{collection, selections})
	if err != nil {
		return Batch{}, err
	}
	return s.repo.createBatch(ctx, owner, collection, selections, request)
}

func (s *Service) GetBatch(ctx context.Context, owner, id string) (Batch, error) {
	return s.repo.batch(ctx, owner, id)
}

func (s *Service) ConfirmBatch(ctx context.Context, owner, batch, key string) (Batch, error) {
	request, err := requestAction(batchConfirm, key, batch)
	if err != nil {
		return Batch{}, err
	}
	if err := s.repo.bindBatchConfirmation(ctx, owner, batch, request); err != nil {
		return Batch{}, err
	}
	view, err := s.repo.batch(ctx, owner, batch)
	if err != nil {
		return Batch{}, err
	}
	var firstError error
	for _, item := range view.Items {
		if item.Status != awaitingUpload {
			continue
		}
		childKey := idempotency.Digest([]byte(key + "\x00" + batch + "\x00" + item.ID))
		_, err := s.confirmItem(ctx, owner, batch, item.ID, childKey, batchChild)
		if firstError == nil {
			firstError = err
		}
	}
	if firstError != nil {
		return Batch{}, firstError
	}
	return s.repo.batch(ctx, owner, batch)
}

func (s *Service) ConfirmItem(ctx context.Context, owner, batch, item, key string) (Item, error) {
	return s.confirmItem(ctx, owner, batch, item, key, itemConfirm)
}

func (s *Service) confirmItem(ctx context.Context, owner, batch, item, key, scope string) (Item, error) {
	request, err := requestAction(scope, key, [2]string{batch, item})
	if err != nil {
		return Item{}, err
	}
	previous, err := s.repo.replay(ctx, owner, request)
	if err != nil {
		return Item{}, err
	}
	current, err := s.repo.item(ctx, owner, batch, item)
	if err != nil || previous != "" {
		return current, err
	}
	var media inspection
	if current.Status == awaitingUpload {
		upload, err := s.repo.upload(ctx, owner, current.UploadID)
		if err != nil {
			return Item{}, err
		}
		media, err = s.inspect(ctx, upload, current.SourceKind)
		if err != nil {
			return Item{}, err
		}
	}
	return s.repo.confirmItem(ctx, owner, batch, item, request, media)
}

func (s *Service) ConfirmVideo(ctx context.Context, owner, key string, body Selection) (Video, error) {
	selection, err := normalizedSelection(body, true)
	if err != nil {
		return Video{}, err
	}
	request, err := requestAction(videoScope, key, selection)
	if err != nil {
		return Video{}, err
	}
	previous, err := s.repo.replay(ctx, owner, request)
	if err != nil {
		return Video{}, err
	}
	if previous != "" {
		return s.repo.video(ctx, owner, previous)
	}
	upload, err := s.repo.upload(ctx, owner, selection.UploadID)
	if err != nil {
		return Video{}, err
	}
	var media inspection
	if upload.ConfirmedVideoID == nil {
		media, err = s.inspect(ctx, upload, selection.SourceKind)
		if err != nil {
			return Video{}, err
		}
	}
	return s.repo.confirmVideo(ctx, owner, selection, request, media)
}

func (s *Service) GetVideo(ctx context.Context, owner, id string) (Video, error) {
	return s.repo.video(ctx, owner, id)
}

func (s *Service) inspect(ctx context.Context, upload uploadRow, kind string) (inspection, error) {
	if err := uploadUsable(upload, kind); err != nil {
		return inspection{Err: err}, nil
	}
	release, err := s.ioSlot(ctx)
	if err != nil {
		return inspection{}, err
	}
	defer release()
	var video *videoMetadata
	duration, err := s.files.Seal(ctx, upload.StagingObjectKey, storage.SourceKey(upload.ID), upload.SizeBytes, upload.ContentSHA256,
		func(path string) (int64, error) {
			var duration int64
			var err error
			if kind == "video" {
				metadata, probeErr := probeVideo(ctx, s.probeBinary, path)
				video = &metadata
				duration, err = metadata.DurationMS, probeErr
			} else {
				duration, err = probeSubtitle(path, upload.ContentType)
			}
			if err == nil && duration > s.maxDurationMS {
				return 0, ErrMediaTooLong
			}
			return duration, err
		})
	if err != nil && ErrorCode(err) == "" {
		return inspection{}, err
	}
	return inspection{Duration: duration, Video: video, Err: err}, nil
}

func uploadUsable(upload uploadRow, sourceKind string) error {
	if (upload.ContentType == mimeMP4) != (sourceKind == "video") {
		return ErrInvalidMedia
	}
	if !time.Now().Before(upload.ExpiresAt) {
		return ErrUploadExpired
	}
	return nil
}

func ErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrIncomplete):
		return "UPLOAD_INCOMPLETE"
	case errors.Is(err, storage.ErrSizeMismatch):
		return "UPLOAD_SIZE_MISMATCH"
	case errors.Is(err, storage.ErrDigestMismatch):
		return "UPLOAD_DIGEST_MISMATCH"
	case errors.Is(err, ErrInvalidMedia):
		return "INVALID_MEDIA"
	case errors.Is(err, ErrMediaTooLong):
		return "MEDIA_TOO_LONG"
	case errors.Is(err, ErrUploadExpired):
		return "UPLOAD_EXPIRED"
	case errors.Is(err, ErrUploadClaimed):
		return "UPLOAD_ALREADY_CLAIMED"
	default:
		return ""
	}
}

func normalizedSelection(input Selection, single bool) (Selection, error) {
	id, err := uuid.Parse(input.UploadID)
	if err != nil || len(input.UploadID) != 36 {
		return Selection{}, InvalidInput("upload_id must be a UUID")
	}
	input.UploadID = id.String()
	input.Title = strings.TrimSpace(input.Title)
	if n := utf8.RuneCountInString(input.Title); n < 1 || n > 255 {
		return Selection{}, InvalidInput("title must contain 1 to 255 characters")
	}
	if input.SourceKind != "video" && input.SourceKind != "subtitle" {
		return Selection{}, InvalidInput("source_kind must be video or subtitle")
	}
	if input.ProcessingOptions == nil && single {
		input.ProcessingOptions = []string{"qa_index"}
	}
	input.ProcessingOptions, err = normalizeOptions(input.ProcessingOptions)
	return input, err
}

func normalizeOptions(values []string) ([]string, error) {
	if len(values) == 0 || len(values) > 5 {
		return nil, InvalidInput("select one to five processing options")
	}
	options := make(map[string]bool)
	for _, option := range values {
		switch option {
		case "summary", "key_points", "chapters", "illustrated_note", "text_note", "qa_index":
		default:
			return nil, InvalidInput("invalid processing option")
		}
		if options[option] {
			return nil, InvalidInput("processing_options must be unique")
		}
		options[option] = true
	}
	if options["illustrated_note"] && options["text_note"] {
		return nil, InvalidInput("请选择纯文字或带截图的笔记。")
	}
	result := append([]string(nil), values...)
	sort.Strings(result)
	return result, nil
}

func requestAction(scope, key string, input any) (action, error) {
	if err := idempotency.Validate(key); err != nil {
		return action{}, err
	}
	body, err := json.Marshal(input)
	if err != nil {
		return action{}, err
	}
	return action{scope: scope, key: key, digest: idempotency.Digest(body)}, nil
}

func (s *Service) sign(upload uploadRow) []byte {
	mac := hmac.New(sha256.New, s.signingKey[:])
	_, _ = fmt.Fprintf(mac, "%s\n%d", upload.ID, upload.ExpiresAt.Unix())
	return mac.Sum(nil)
}

func (s *Service) ioSlot(ctx context.Context) (func(), error) {
	select {
	case s.ioSlots <- struct{}{}:
		return func() { <-s.ioSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
