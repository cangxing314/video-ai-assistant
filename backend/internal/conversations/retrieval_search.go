package conversations

import (
	"context"

	"gorm.io/gorm"

	"videoassistant/backend/internal/indexing"
)

type ManifestTranscriptResult struct {
	VideoID string `json:"video_id"`
	indexing.TranscriptSearchResult
}

// SearchManifestTranscript searches one member of a Go-generated, server-owned manifest.
func (r *Repository) SearchManifestTranscript(ctx context.Context, owner string, manifest RetrievalManifest, video string,
	options indexing.TranscriptSearchOptions,
) (ManifestTranscriptResult, error) {
	for _, member := range manifest.Members {
		if member.VideoID != video {
			continue
		}
		return r.searchManifestMember(ctx, owner, manifest, member, options)
	}
	return ManifestTranscriptResult{}, ErrNotFound
}

func (r *Repository) searchManifestMember(ctx context.Context, owner string, manifest RetrievalManifest, member RetrievalMember,
	options indexing.TranscriptSearchOptions,
) (ManifestTranscriptResult, error) {
	if member.VersionID == nil || member.TranscriptIndex == nil || member.TranscriptIndex.VersionID != *member.VersionID {
		return ManifestTranscriptResult{}, indexing.ErrNoPublishedTranscript
	}
	authorizedVersion := manifestVersionScope(owner, manifest, member)
	if authorizedVersion == nil {
		return ManifestTranscriptResult{}, ErrNotFound
	}
	result, err := indexing.SearchFrozenTranscript(ctx, r.db, owner, *member.TranscriptIndex, options, authorizedVersion)
	if err != nil {
		return ManifestTranscriptResult{}, err
	}
	return ManifestTranscriptResult{VideoID: member.VideoID, TranscriptSearchResult: result}, nil
}

func manifestVersionScope(owner string, manifest RetrievalManifest, member RetrievalMember) func(*gorm.DB) *gorm.DB {
	switch manifest.ScopeType {
	case "video":
		return func(db *gorm.DB) *gorm.DB {
			return OwnedVideoVersion(db, owner, manifest.ConversationID).Where("v.id = ?", member.VideoID)
		}
	case "collection":
		return func(db *gorm.DB) *gorm.DB {
			return OwnedCollectionVideoVersion(db, owner, manifest.ConversationID, member.VideoID).
				Where("c.collection_id = ? AND c.collection_revision = ? AND sm.membership_id = ?",
					manifest.CollectionID, manifest.CollectionRevision, member.MembershipID)
		}
	default:
		return nil
	}
}
