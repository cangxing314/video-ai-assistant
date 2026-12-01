package conversations

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/videos"
)

type CollectionConversation struct {
	ID                      string             `json:"id"`
	ScopeType               string             `json:"scope_type"`
	CollectionID            string             `json:"collection_id"`
	CollectionRevision      uint64             `json:"collection_revision"`
	CurrentRevision         uint64             `json:"current_collection_revision"`
	ScopeChanged            bool               `json:"scope_changed" gorm:"-"`
	SnapshotMemberCount     int                `json:"snapshot_member_count"`
	InaccessibleMemberCount int                `json:"inaccessible_member_count" gorm:"-"`
	ReadyMemberCount        int                `json:"ready_member_count" gorm:"-"`
	UnreadyMemberCount      int                `json:"unready_member_count" gorm:"-"`
	Members                 []CollectionMember `json:"members" gorm:"-"`
}

type CollectionMember struct {
	VideoID       string  `json:"video_id"`
	VersionID     *string `json:"version_id"`
	Position      uint64  `json:"position"`
	QAIndexStatus string  `json:"qa_index_status" gorm:"-"`
}

func (r *Repository) CreateCollection(ctx context.Context, owner, collection string, revision uint64, key string) (CollectionConversation, error) {
	if err := idempotency.Validate(key); err != nil {
		return CollectionConversation{}, err
	}
	const scope = "conversation.create.collection"
	digest := idempotency.Digest(fmt.Appendf(nil, "%s\x00%d", collection, revision))
	var result CollectionConversation
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return notFound(err)
		}
		var current struct{ Revision uint64 }
		err := tx.Table("collections").Select("revision").Where("id = ? AND owner_id = ?", collection, owner).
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
			result, err = readCollectionConversation(tx, owner, previous)
			if err != nil {
				return err
			}
			if result.CollectionID != collection || result.CollectionRevision != revision {
				return ErrNotFound
			}
			return nil
		}
		if revision != current.Revision {
			return collections.RevisionConflict{Current: current.Revision}
		}

		id := uuid.NewString()
		if err := tx.Table("conversations").Create(map[string]any{
			"id": id, "owner_id": owner, "scope_type": "collection", "collection_id": collection, "collection_revision": revision,
		}).Error; err != nil {
			return err
		}
		// The collection lock prevents membership changes. One statement captures all visible versions.
		err = tx.Exec(`INSERT INTO conversation_collection_members (conversation_id, membership_id, video_id, version_id, position)
			SELECT ?, m.membership_id, m.video_id, vv.id, m.position
			FROM collection_items AS m
			JOIN videos AS v ON v.id = m.video_id AND v.owner_id = m.owner_id AND v.deleted_at IS NULL
			LEFT JOIN `+videos.CurrentVersionJoin+`
			WHERE m.collection_id = ? AND m.owner_id = ?`, id, collection, owner).Error
		if err != nil {
			return err
		}
		if err := idempotency.Remember(tx, owner, scope, key, digest, id, now); err != nil {
			return err
		}
		result, err = readCollectionConversation(tx, owner, id)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return CollectionConversation{}, err
	}
	return result, nil
}

func readCollectionConversation(db *gorm.DB, owner, id string) (CollectionConversation, error) {
	result, _, err := readCollectionSnapshot(db, owner, id)
	return result, err
}

func readCollectionSnapshot(db *gorm.DB, owner, id string) (CollectionConversation, []retrievalMemberRow, error) {
	var result CollectionConversation
	err := ownedCollectionConversation(db, owner, id).
		Select(`c.id, c.scope_type, c.collection_id, c.collection_revision, k.revision AS current_revision,
			(SELECT COUNT(*) FROM conversation_collection_members AS n WHERE n.conversation_id = c.id) AS snapshot_member_count`).
		Take(&result).Error
	if err != nil {
		return CollectionConversation{}, nil, notFound(err)
	}
	var rows []retrievalMemberRow
	err = visibleCollectionMembers(ownedCollectionConversation(db, owner, id)).
		Select(`sm.video_id, sm.version_id, sm.position, sm.membership_id, (sm.version_id <=> vv.id) AS version_matches,
			p.build_id, p.revision AS publication_revision`).
		Joins("LEFT JOIN " + videos.CurrentVersionJoin).
		Joins(indexing.PublishedTranscriptLeftJoinSQL("sm.version_id")).
		Order("sm.position").Find(&rows).Error
	if err != nil {
		return CollectionConversation{}, nil, err
	}
	result.Members = make([]CollectionMember, 0, len(rows))
	result.InaccessibleMemberCount = result.SnapshotMemberCount - len(rows)
	result.ScopeChanged = result.CollectionRevision != result.CurrentRevision || result.InaccessibleMemberCount != 0
	for _, row := range rows {
		switch {
		case row.VersionID == nil:
			row.QAIndexStatus = "no_version"
		case row.BuildID != nil:
			row.QAIndexStatus = "ready"
			result.ReadyMemberCount++
		default:
			row.QAIndexStatus = "no_published_index"
		}
		result.Members = append(result.Members, row.CollectionMember)
		result.ScopeChanged = result.ScopeChanged || !row.VersionMatches
	}
	result.UnreadyMemberCount = len(rows) - result.ReadyMemberCount
	return result, rows, nil
}

// OwnedCollectionVideoVersion joins a member's pinned version while checking its live membership.
func OwnedCollectionVideoVersion(db *gorm.DB, owner, conversation, video string) *gorm.DB {
	return visibleCollectionMembers(ownedCollectionConversation(db, owner, conversation)).
		Joins("JOIN video_versions AS vv ON vv.id = sm.version_id AND vv.video_id = v.id").
		Where("sm.video_id = ?", video)
}

func ownedCollectionConversation(db *gorm.DB, owner, id string) *gorm.DB {
	return db.Table("conversations AS c").
		Joins("JOIN collections AS k ON k.id = c.collection_id AND k.owner_id = c.owner_id").
		Joins("JOIN users AS u ON u.id = c.owner_id AND u.status = 'active'").
		Where("c.id = ? AND c.owner_id = ? AND c.scope_type = 'collection'", id, owner)
}

func visibleCollectionMembers(query *gorm.DB) *gorm.DB {
	return query.Joins("JOIN conversation_collection_members AS sm ON sm.conversation_id = c.id").
		Joins("JOIN collection_items AS m ON " + snapshotMembership).
		Joins("JOIN videos AS v ON " + liveSnapshotVideo)
}

const snapshotMembership = `m.collection_id = c.collection_id AND m.owner_id = c.owner_id
	AND m.video_id = sm.video_id AND m.membership_id = sm.membership_id`

const liveSnapshotVideo = "v.id = sm.video_id AND v.owner_id = m.owner_id AND v.deleted_at IS NULL"
