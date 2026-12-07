package conversations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/observability"
)

var (
	ErrConversationBusy = errors.New("the conversation already has an active run")
	ErrInvalidRunInput  = errors.New("invalid question, graph revision, retrieval limits or playback position")
)

type RunSearchLimits struct {
	MemberLimit   int `json:"member_limit"`
	HitsPerMember int `json:"hits_per_member"`
}

func (l RunSearchLimits) valid() bool {
	return l.MemberLimit > 0 && l.HitsPerMember > 0 && l.HitsPerMember <= indexing.MaxTranscriptSearchHits
}

type PrepareRunInput struct {
	Question        string
	GraphRevision   string
	SearchLimits    RunSearchLimits
	PlaybackMS      *int64
	PlaybackVideoID string
	WebEnabled      bool `json:",omitempty"`
}

type PreparedRun struct {
	ID             string `json:"run_id"`
	ConversationID string `json:"conversation_id"`
	ExecutionEpoch uint64 `json:"execution_epoch"`
	GraphRevision  string `json:"graph_revision"`
	Status         string `json:"status"`
	Kind           string `json:"-"`
}

type runSnapshot struct {
	Question          string            `json:"question"`
	Manifest          RetrievalManifest `json:"retrieval_manifest"`
	PlaybackMS        *int64            `json:"playback_ms,omitempty"`
	PlaybackVideoID   string            `json:"playback_video_id,omitempty"`
	WebEnabled        bool              `json:"web_enabled"`
	VisualEnabled     *bool             `json:"visual_enabled,omitempty"`
	EvaluationProfile string            `json:"evaluation_profile,omitempty"`
}

type runLimits struct {
	Search     RunSearchLimits `json:"search"`
	ModelCalls int64           `json:"model_calls,omitempty"`
}

// PrepareRun stores the question, search scope and limits along with the active run and its replay key.
func (r *Repository) PrepareRun(ctx context.Context, owner, conversation, key string, input PrepareRunInput) (PreparedRun, error) {
	if err := idempotency.Validate(key); err != nil {
		return PreparedRun{}, err
	}
	if !utf8.ValidString(input.Question) || strings.TrimSpace(input.Question) == "" || utf8.RuneCountInString(input.Question) > 8000 ||
		!utf8.ValidString(input.GraphRevision) || strings.TrimSpace(input.GraphRevision) == "" || utf8.RuneCountInString(input.GraphRevision) > 64 ||
		!input.SearchLimits.valid() || (input.PlaybackMS == nil && input.PlaybackVideoID != "") ||
		(input.PlaybackMS != nil && (*input.PlaybackMS < 0 || *input.PlaybackMS > math.MaxInt64/1000-1000)) {
		return PreparedRun{}, ErrInvalidRunInput
	}
	request, err := json.Marshal(input)
	if err != nil {
		return PreparedRun{}, err
	}
	const scope = "conversation.run.prepare"
	digest := idempotency.Digest(append([]byte(conversation+"\x00"), request...))
	var result PreparedRun
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return notFound(err)
		}
		var current struct {
			ActiveRunID    *string
			NextMessageSeq uint64
		}
		err := tx.Table("conversations").Select("active_run_id, next_message_seq").Where("id = ? AND owner_id = ?", conversation, owner).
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
			run, snapshot, _, err := readRunSnapshot(tx, owner, previous)
			if err != nil {
				return err
			}
			if run.ConversationID != conversation {
				return ErrNotFound
			}
			if _, err := readManifestMemberAccess(tx, owner, snapshot.Manifest); err != nil {
				return err
			}
			result = run
			return nil
		}
		manifest, err := readRetrievalManifest(tx, owner, conversation)
		if err != nil {
			return err
		}
		if current.ActiveRunID != nil {
			return ErrConversationBusy
		}
		saved := runSnapshot{Question: input.Question, Manifest: manifest, PlaybackMS: input.PlaybackMS,
			PlaybackVideoID: input.PlaybackVideoID, WebEnabled: input.WebEnabled}
		if saved.PlaybackMS != nil {
			if manifest.ScopeType == "video" && saved.PlaybackVideoID == "" {
				saved.PlaybackVideoID = manifest.Members[0].VideoID
			}
			allowed := false
			for _, member := range manifest.Members {
				allowed = allowed || member.VideoID == saved.PlaybackVideoID && member.VersionID != nil
			}
			if !allowed {
				return ErrInvalidRunInput
			}
		}
		snapshot, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		limits, err := json.Marshal(runLimits{Search: input.SearchLimits, ModelCalls: r.execution.RunModelCalls})
		if err != nil {
			return err
		}
		var version *string
		if manifest.ScopeType == "video" {
			version = manifest.Members[0].VersionID
		}
		result = PreparedRun{ID: uuid.NewString(), ConversationID: conversation, GraphRevision: input.GraphRevision, Status: "queued", Kind: "chat"}
		if err := tx.Table("runs").Create(map[string]any{
			"id": result.ID, "owner_id": owner, "conversation_id": conversation, "version_id": version,
			"kind": result.Kind, "status": result.Status, "graph_revision": input.GraphRevision,
			"input_snapshot": string(snapshot), "limits": string(limits), "request_id": observability.RequestID(tx.Statement.Context),
			"deadline_at": gorm.Expr("TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6))", int64(r.execution.runDeadline().Seconds())),
		}).Error; err != nil {
			return err
		}
		if err := tx.Table("messages").Create(map[string]any{
			"id": uuid.NewString(), "conversation_id": conversation, "run_id": result.ID,
			"seq": current.NextMessageSeq, "role": "user", "body": input.Question, "status": "succeeded",
		}).Error; err != nil {
			return err
		}
		if err := tx.Table("conversations").Where("id = ?", conversation).
			UpdateColumns(map[string]any{"active_run_id": result.ID, "next_message_seq": current.NextMessageSeq + 1}).Error; err != nil {
			return err
		}
		return idempotency.Remember(tx, owner, scope, key, digest, result.ID, now)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PreparedRun{}, err
	}
	return result, nil
}

func readRunSnapshot(db *gorm.DB, owner, id string) (PreparedRun, runSnapshot, RunSearchLimits, error) {
	var row struct {
		PreparedRun
		ScopeType          string
		CollectionID       *string
		CollectionRevision *uint64
		VersionID          *string
		InputSnapshot      []byte
		Limits             []byte
	}
	err := db.Table("runs AS r").
		Select(`r.id, r.conversation_id, r.execution_epoch, r.graph_revision, r.status, r.kind, r.version_id,
			r.input_snapshot, r.limits, c.scope_type, c.collection_id, c.collection_revision`).
		Joins("JOIN conversations AS c ON c.id = r.conversation_id AND c.owner_id = r.owner_id").
		Joins("JOIN users AS u ON u.id = r.owner_id AND u.status = 'active'").
		Where("r.id = ? AND r.owner_id = ? AND r.kind IN ('chat','evaluation')", id, owner).Take(&row).Error
	if err != nil {
		return PreparedRun{}, runSnapshot{}, RunSearchLimits{}, notFound(err)
	}
	var snapshot runSnapshot
	if err := json.Unmarshal(row.InputSnapshot, &snapshot); err != nil {
		return PreparedRun{}, runSnapshot{}, RunSearchLimits{}, err
	}
	var limits runLimits
	if err := json.Unmarshal(row.Limits, &limits); err != nil {
		return PreparedRun{}, runSnapshot{}, RunSearchLimits{}, err
	}
	manifest := snapshot.Manifest
	if manifest.ConversationID != row.ConversationID || manifest.ScopeType != row.ScopeType || manifest.Members == nil || !limits.Search.valid() {
		return PreparedRun{}, runSnapshot{}, RunSearchLimits{}, ErrNotFound
	}
	switch manifest.ScopeType {
	case "video":
		if row.VersionID == nil || len(manifest.Members) != 1 || manifest.Members[0].VersionID == nil || *manifest.Members[0].VersionID != *row.VersionID {
			return PreparedRun{}, runSnapshot{}, RunSearchLimits{}, ErrNotFound
		}
	case "collection":
		if row.VersionID != nil || row.CollectionID == nil || row.CollectionRevision == nil ||
			manifest.CollectionID != *row.CollectionID || manifest.CollectionRevision != *row.CollectionRevision {
			return PreparedRun{}, runSnapshot{}, RunSearchLimits{}, ErrNotFound
		}
	default:
		return PreparedRun{}, runSnapshot{}, RunSearchLimits{}, ErrNotFound
	}
	return row.PreparedRun, snapshot, limits.Search, nil
}

// SearchRunTranscript applies the run's stored publication references and retrieval budget.
func (r *Repository) SearchRunTranscript(ctx context.Context, owner, run, query, milvus string, embedding *config.EmbeddingConfig) (ManifestTranscriptScopeResult, error) {
	_, snapshot, limits, err := readRunSnapshot(r.db.WithContext(ctx), owner, run)
	if err != nil {
		return ManifestTranscriptScopeResult{}, err
	}
	return r.SearchManifestScopeTranscript(ctx, owner, snapshot.Manifest, limits.MemberLimit, indexing.TranscriptSearchOptions{
		MilvusEndpoint: milvus, Query: query, Limit: limits.HitsPerMember, Embedding: embedding,
	})
}

// RunMemberVersion selects a frozen member and joins its currently authorized version.
// The caller must read the evidence in the same repeatable-read transaction.
func RunMemberVersion(tx *gorm.DB, owner, run, video string) (*gorm.DB, error) {
	_, snapshot, _, err := readRunSnapshot(tx, owner, run)
	if err != nil {
		return nil, err
	}
	for _, member := range snapshot.Manifest.Members {
		if member.VideoID == video && member.VersionID != nil {
			scope := manifestVersionScope(owner, snapshot.Manifest, member)(tx)
			return scope.Where("vv.id = ?", *member.VersionID), nil
		}
	}
	return nil, ErrNotFound
}
