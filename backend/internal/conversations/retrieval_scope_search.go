package conversations

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/gorm"

	"videoassistant/backend/internal/indexing"
)

type ManifestTranscriptScopeResult struct {
	ConversationID          string                     `json:"conversation_id"`
	InaccessibleMemberCount int                        `json:"inaccessible_member_count"`
	Members                 []ManifestTranscriptMember `json:"members"`
}

type ManifestTranscriptMember struct {
	VideoID    string                           `json:"video_id"`
	VideoTitle string                           `json:"video_title"`
	VersionID  *string                          `json:"version_id"`
	Position   uint64                           `json:"position"`
	Status     string                           `json:"status"`
	Result     *indexing.TranscriptSearchResult `json:"result,omitempty"`
}

type manifestTranscriptAttempt struct {
	member RetrievalMember
	status string
	query  *indexing.FrozenTranscriptQuery
}

// SearchManifestScopeTranscript searches a Go-owned manifest in snapshot order.
// memberLimit bounds the number of attempted members; options.Limit bounds hits per member.
func (r *Repository) SearchManifestScopeTranscript(ctx context.Context, owner string, manifest RetrievalManifest, memberLimit int,
	options indexing.TranscriptSearchOptions,
) (ManifestTranscriptScopeResult, error) {
	return r.searchManifestScopeTranscript(ctx, owner, manifest, memberLimit, options, nil)
}

func (r *Repository) searchManifestScopeTranscript(ctx context.Context, owner string, manifest RetrievalManifest, memberLimit int,
	options indexing.TranscriptSearchOptions, checkExecution func(*gorm.DB) error,
) (ManifestTranscriptScopeResult, error) {
	if memberLimit < 1 {
		return ManifestTranscriptScopeResult{}, errors.New("search member limit must be positive")
	}
	if err := options.Validate(); err != nil {
		return ManifestTranscriptScopeResult{}, err
	}

	db := r.db.WithContext(ctx)
	readOnly := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	var access map[manifestMemberKey]string
	if err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		access, err = readManifestMemberAccess(tx, owner, manifest)
		return err
	}, readOnly); err != nil {
		return ManifestTranscriptScopeResult{}, err
	}

	attempts := make([]manifestTranscriptAttempt, 0, len(manifest.Members))
	remaining := memberLimit
	for _, member := range manifest.Members {
		if _, ok := access[manifestKey(member)]; !ok {
			continue
		}
		attempt := manifestTranscriptAttempt{member: member}
		switch {
		case member.VersionID == nil:
			attempt.status = "no_version"
		case member.TranscriptIndex == nil:
			attempt.status = "no_published_index"
		case remaining == 0:
			attempt.status = "budget_exhausted"
		default:
			remaining--
			if checkExecution != nil {
				if err := checkExecution(db); err != nil {
					return ManifestTranscriptScopeResult{}, err
				}
			}
			query, err := indexing.QueryFrozenTranscript(ctx, db, owner, *member.TranscriptIndex, options, manifestVersionScope(owner, manifest, member))
			if err != nil {
				if !frozenIndexUnavailable(err) {
					return ManifestTranscriptScopeResult{}, err
				}
				attempt.status = "index_unavailable"
			} else {
				attempt.query = &query
			}
		}
		attempts = append(attempts, attempt)
	}

	result := ManifestTranscriptScopeResult{
		ConversationID: manifest.ConversationID,
		Members:        make([]ManifestTranscriptMember, 0, len(attempts)),
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		// Resolve all candidates against one final authorization snapshot.
		if checkExecution != nil {
			if err := checkExecution(tx); err != nil {
				return err
			}
		}
		access, err := readManifestMemberAccess(tx, owner, manifest)
		if err != nil {
			return err
		}
		for _, attempt := range attempts {
			member := attempt.member
			title, ok := access[manifestKey(member)]
			if !ok {
				continue
			}
			entry := ManifestTranscriptMember{
				VideoID: member.VideoID, VideoTitle: title, VersionID: member.VersionID, Position: member.Position, Status: attempt.status,
			}
			if attempt.query != nil {
				hits, err := attempt.query.Resolve(ctx, tx, manifestVersionScope(owner, manifest, member))
				if err != nil {
					if !frozenIndexUnavailable(err) {
						return err
					}
					entry.Status = "index_unavailable"
				} else {
					entry.Status, entry.Result = "searched", &hits
				}
			}
			result.Members = append(result.Members, entry)
		}
		return nil
	}, readOnly)
	if err != nil {
		return ManifestTranscriptScopeResult{}, err
	}
	result.InaccessibleMemberCount = len(manifest.Members) - len(result.Members)
	return result, nil
}

func frozenIndexUnavailable(err error) bool {
	return errors.Is(err, indexing.ErrNoPublishedTranscript) || errors.Is(err, indexing.ErrVerifiedBuildRequired) ||
		errors.Is(err, indexing.ErrEmbeddingConfigMismatch) || errors.Is(err, errQueryEmbeddingUnavailable)
}

type manifestMemberKey struct {
	VideoID, VersionID, MembershipID string
}

func manifestKey(member RetrievalMember) manifestMemberKey {
	key := manifestMemberKey{VideoID: member.VideoID, MembershipID: member.MembershipID}
	if member.VersionID != nil {
		key.VersionID = *member.VersionID
	}
	return key
}

func readManifestMemberAccess(db *gorm.DB, owner string, manifest RetrievalManifest) (map[manifestMemberKey]string, error) {
	type memberAccess struct {
		VideoID, VersionID, MembershipID, Title string
	}
	switch manifest.ScopeType {
	case "video":
		var row memberAccess
		err := OwnedVideoVersion(db, owner, manifest.ConversationID).
			Select("v.id AS video_id, vv.id AS version_id, v.title").Take(&row).Error
		if err != nil {
			return nil, notFound(err)
		}
		return map[manifestMemberKey]string{{VideoID: row.VideoID, VersionID: row.VersionID}: row.Title}, nil
	case "collection":
		collection := func() *gorm.DB {
			return ownedCollectionConversation(db, owner, manifest.ConversationID).
				Where("c.collection_id = ? AND c.collection_revision = ?", manifest.CollectionID, manifest.CollectionRevision)
		}
		var parent struct{ ID string }
		if err := collection().Select("c.id").Take(&parent).Error; err != nil {
			return nil, notFound(err)
		}
		var rows []memberAccess
		err := visibleCollectionMembers(collection()).
			Select("sm.video_id, COALESCE(sm.version_id, '') AS version_id, sm.membership_id, v.title").Find(&rows).Error
		if err != nil {
			return nil, err
		}
		access := make(map[manifestMemberKey]string, len(rows))
		for _, row := range rows {
			access[manifestMemberKey{VideoID: row.VideoID, VersionID: row.VersionID, MembershipID: row.MembershipID}] = row.Title
		}
		return access, nil
	default:
		return nil, ErrNotFound
	}
}
