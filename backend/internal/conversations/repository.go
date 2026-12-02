package conversations

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/videos"
)

var (
	ErrNotFound       = errors.New("resource not found")
	ErrVersionChanged = errors.New("the video version has changed")
)

type Conversation struct {
	ID        string `json:"id"`
	VideoID   string `json:"video_id"`
	VersionID string `json:"version_id"`
}

type Repository struct {
	db        *gorm.DB
	execution AgentExecution
}

func NewRepository(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) WithAgentExecution(execution AgentExecution) *Repository {
	r.execution = execution
	return r
}

func (r *Repository) CreateVideo(ctx context.Context, owner, video, version, key string) (Conversation, error) {
	if err := idempotency.Validate(key); err != nil {
		return Conversation{}, err
	}
	const scope = "conversation.create.video"
	digest := idempotency.Digest([]byte(video + "\x00" + version))
	var result Conversation
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return notFound(err)
		}
		var current struct{ VersionID *string }
		err := tx.Table("videos AS v").Select("vv.id AS version_id").
			Joins("LEFT JOIN "+videos.CurrentVersionJoin).
			Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", video, owner).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current).Error
		if err != nil {
			return notFound(err)
		}

		now := time.Now().UTC()
		previous, err := idempotency.Lookup(tx, owner, scope, key, digest, now)
		if err != nil {
			return err
		}
		if previous != "" {
			result, err = readConversation(tx, owner, previous)
			if err != nil {
				return err
			}
			if result.VideoID != video || result.VersionID != version {
				return ErrNotFound
			}
			return nil
		}
		if current.VersionID == nil || *current.VersionID != version {
			return ErrVersionChanged
		}

		result = Conversation{ID: uuid.NewString(), VideoID: video, VersionID: version}
		if err := tx.Table("conversations").Create(map[string]any{
			"id": result.ID, "owner_id": owner, "video_id": video, "version_id": version,
		}).Error; err != nil {
			return err
		}
		return idempotency.Remember(tx, owner, scope, key, digest, result.ID, now)
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Conversation{}, err
	}
	return result, nil
}

func (r *Repository) Get(ctx context.Context, owner, id string) (any, error) {
	var result any
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scope, err := ownedScopeType(tx, owner, id)
		if err != nil {
			return err
		}
		switch scope {
		case "video":
			result, err = readConversation(tx, owner, id)
		case "collection":
			result, err = readCollectionConversation(tx, owner, id)
		default:
			return ErrNotFound
		}
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return result, err
}

func ownedScopeType(db *gorm.DB, owner, id string) (string, error) {
	var scope struct{ ScopeType string }
	err := db.Table("conversations").Select("scope_type").Where("id = ? AND owner_id = ?", id, owner).Take(&scope).Error
	return scope.ScopeType, notFound(err)
}

func readConversation(db *gorm.DB, owner, id string) (Conversation, error) {
	var result Conversation
	err := OwnedVideoVersion(db, owner, id).Select("c.id, c.video_id, c.version_id").Take(&result).Error
	return result, notFound(err)
}

// OwnedVideoVersion scopes reads to the saved version and checks live authorization.
func OwnedVideoVersion(db *gorm.DB, owner, id string) *gorm.DB {
	return db.Table("conversations AS c").
		Joins("JOIN videos AS v ON v.id = c.video_id AND v.owner_id = c.owner_id AND v.deleted_at IS NULL").
		Joins("JOIN video_versions AS vv ON vv.id = c.version_id AND vv.video_id = v.id").
		Joins("JOIN users AS u ON u.id = c.owner_id AND u.status = 'active'").
		Where("c.id = ? AND c.owner_id = ? AND c.scope_type = 'video'", id, owner)
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}
