package conversations

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/gorm"

	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/transcript"
)

var ErrScopeChanged = errors.New("the collection conversation scope has changed")

type RetrievalManifest struct {
	ConversationID     string            `json:"conversation_id"`
	ScopeType          string            `json:"scope_type"`
	CollectionID       string            `json:"collection_id,omitempty"`
	CollectionRevision uint64            `json:"collection_revision,omitempty"`
	Members            []RetrievalMember `json:"members"`
}

type RetrievalMember struct {
	VideoID         string                          `json:"video_id"`
	VersionID       *string                         `json:"version_id"`
	Position        uint64                          `json:"position"`
	MembershipID    string                          `json:"membership_id,omitempty"`
	TranscriptIndex *indexing.TranscriptPublication `json:"transcript_index"`
	FrameAnalyses   *[]string                       `json:"frame_analyses,omitempty"`
}

type retrievalMemberRow struct {
	CollectionMember
	MembershipID        string
	BuildID             *string
	PublicationRevision uint64
	VersionMatches      bool
}

// BuildRetrievalManifest captures the authorized scope and published builds in one database snapshot.
// Callers must recheck authorization when using a saved manifest to retrieve evidence.
func (r *Repository) BuildRetrievalManifest(ctx context.Context, owner, id string) (RetrievalManifest, error) {
	var result RetrievalManifest
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = readRetrievalManifest(tx, owner, id)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return RetrievalManifest{}, err
	}
	return result, nil
}

func readRetrievalManifest(db *gorm.DB, owner, id string) (RetrievalManifest, error) {
	scopeType, err := ownedScopeType(db, owner, id)
	if err != nil {
		return RetrievalManifest{}, err
	}
	result := RetrievalManifest{ConversationID: id, ScopeType: scopeType}
	switch scopeType {
	case "video":
		var row retrievalMemberRow
		err := OwnedVideoVersion(db, owner, id).
			Select("c.video_id, c.version_id, 1 AS position, p.build_id, p.revision AS publication_revision").
			Joins(indexing.PublishedTranscriptLeftJoinSQL("c.version_id")).Take(&row).Error
		if err != nil {
			return RetrievalManifest{}, notFound(err)
		}
		result.Members = []RetrievalMember{row.retrievalMember()}
	case "collection":
		scope, rows, err := readCollectionSnapshot(db, owner, id)
		if err != nil {
			return RetrievalManifest{}, err
		}
		if scope.ScopeChanged {
			return RetrievalManifest{}, ErrScopeChanged
		}
		result.CollectionID, result.CollectionRevision = scope.CollectionID, scope.CollectionRevision
		result.Members = make([]RetrievalMember, 0, len(rows))
		for _, row := range rows {
			result.Members = append(result.Members, row.retrievalMember())
		}
	default:
		return RetrievalManifest{}, ErrNotFound
	}
	return result, nil
}

func (row retrievalMemberRow) retrievalMember() RetrievalMember {
	member := RetrievalMember{
		VideoID: row.VideoID, VersionID: row.VersionID, Position: row.Position, MembershipID: row.MembershipID,
	}
	if row.BuildID != nil {
		member.TranscriptIndex = &indexing.TranscriptPublication{
			VersionID: *row.VersionID, Modality: transcript.Modality, BuildID: *row.BuildID, Revision: row.PublicationRevision,
		}
	}
	return member
}
