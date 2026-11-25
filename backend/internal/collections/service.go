package collections

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidTitle  = errors.New("title must contain 1 to 255 characters")
	ErrInvalidKey    = errors.New("Idempotency-Key must contain 1 to 191 printable ASCII characters")
	ErrInvalidCursor = errors.New("invalid cursor for this collection or account")
)

type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

type cursor struct {
	Owner      string `json:"u"`
	Collection string `json:"c,omitempty"`
	AfterID    string `json:"i,omitempty"`
	Position   uint64 `json:"p,omitempty"`
	Revision   uint64 `json:"r,omitempty"`
}

type Service struct {
	repo      *Repository
	cursorKey [sha256.Size]byte
}

func NewService(repo *Repository, signingKey []byte) *Service {
	key := sha256.Sum256(append([]byte("video-assistant/collection-cursor/v1\x00"), signingKey...))
	return &Service{repo: repo, cursorKey: key}
}

func (s *Service) Create(ctx context.Context, owner, title, key string) (Collection, error) {
	title, err := validateTitle(title)
	if err != nil {
		return Collection{}, err
	}
	if len(key) == 0 || len(key) > 191 || strings.IndexFunc(key, func(r rune) bool {
		return r < '!' || r > '~'
	}) >= 0 {
		return Collection{}, ErrInvalidKey
	}
	return s.repo.create(ctx, owner, title, key)
}

func (s *Service) Get(ctx context.Context, owner, id string) (Collection, error) {
	return s.repo.get(ctx, owner, id)
}

func (s *Service) List(ctx context.Context, owner, value string, limit int) (Page[Collection], error) {
	after, err := s.decodeCursor(value, owner, "")
	if err != nil {
		return Page[Collection]{}, err
	}
	items, err := s.repo.list(ctx, owner, after.AfterID, limit+1)
	if err != nil || len(items) <= limit {
		return Page[Collection]{Items: items}, err
	}
	next := s.encodeCursor(cursor{Owner: owner, AfterID: items[limit-1].ID})
	return Page[Collection]{Items: items[:limit], NextCursor: &next}, nil
}

func (s *Service) Rename(ctx context.Context, owner, id, title string, revision uint64) (Collection, error) {
	title, err := validateTitle(title)
	if err != nil {
		return Collection{}, err
	}
	return s.repo.rename(ctx, owner, id, title, revision)
}

func (s *Service) ListMembers(ctx context.Context, owner, id, value string, limit int) (Page[Member], error) {
	after, err := s.decodeCursor(value, owner, id)
	if err != nil {
		return Page[Member]{}, err
	}
	items, revision, err := s.repo.listMembers(ctx, owner, id, after.Position, after.Revision, limit+1)
	if err != nil || len(items) <= limit {
		return Page[Member]{Items: items}, err
	}
	next := s.encodeCursor(cursor{
		Owner: owner, Collection: id, Position: items[limit-1].Position, Revision: revision,
	})
	return Page[Member]{Items: items[:limit], NextCursor: &next}, nil
}

func (s *Service) AddMember(ctx context.Context, owner, id, videoID string) (Collection, error) {
	return s.repo.addMember(ctx, owner, id, videoID)
}

func (s *Service) RemoveMember(ctx context.Context, owner, id, videoID string) error {
	return s.repo.removeMember(ctx, owner, id, videoID)
}

func (s *Service) MoveMember(ctx context.Context, owner, id, videoID string, before *string, revision uint64) (Collection, error) {
	return s.repo.moveMember(ctx, owner, id, videoID, before, revision)
}

func validateTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if n := utf8.RuneCountInString(title); n < 1 || n > 255 {
		return "", ErrInvalidTitle
	}
	return title, nil
}

func (s *Service) encodeCursor(value cursor) string {
	body, _ := json.Marshal(value)
	payload := base64.RawURLEncoding.EncodeToString(body)
	return payload + "." + base64.RawURLEncoding.EncodeToString(s.signCursor(payload))
}

func (s *Service) decodeCursor(value, owner, collection string) (cursor, error) {
	if value == "" {
		return cursor{}, nil
	}
	payload, encodedSignature, ok := strings.Cut(value, ".")
	if !ok || len(value) > 512 {
		return cursor{}, ErrInvalidCursor
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(encodedSignature)
	if err != nil || !hmac.Equal(signature, s.signCursor(payload)) {
		return cursor{}, ErrInvalidCursor
	}
	body, err := base64.RawURLEncoding.Strict().DecodeString(payload)
	if err != nil {
		return cursor{}, ErrInvalidCursor
	}
	var result cursor
	if err := json.Unmarshal(body, &result); err != nil || result.Owner != owner || result.Collection != collection {
		return cursor{}, ErrInvalidCursor
	}
	return result, nil
}

func (s *Service) signCursor(payload string) []byte {
	mac := hmac.New(sha256.New, s.cursorKey[:])
	_, _ = mac.Write([]byte(payload))
	return mac.Sum(nil)
}
