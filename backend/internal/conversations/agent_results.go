package conversations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"videoassistant/backend/internal/agentservice"
)

type AgentRunView struct {
	ID         string                       `json:"id"`
	Kind       string                       `json:"kind"`
	Status     string                       `json:"status"`
	WebEnabled bool                         `json:"web_enabled"`
	Usage      map[string]AgentUsage        `json:"usage"`
	Result     *agentservice.TextFactResult `json:"result"`
	Evidence   []map[string]any             `json:"evidence"`
}

type AgentUsage struct {
	Calls  int64 `json:"calls"`
	Tokens int64 `json:"tokens"`
}

// ReadAnswerForNote binds the published answer to the note's pinned version in the caller's snapshot.
func ReadAnswerForNote(ctx context.Context, tx *gorm.DB, owner, runID, video, version string) (string, *agentservice.TextFactResult, error) {
	run, snapshot, limits, err := readRunSnapshot(tx, owner, runID)
	if err != nil {
		return "", nil, err
	}
	if run.Kind != "chat" || (run.Status != "succeeded" && run.Status != "partially_succeeded") {
		return "", nil, ErrNotFound
	}
	access, err := readManifestMemberAccess(tx, owner, snapshot.Manifest)
	if err != nil {
		return "", nil, err
	}
	for _, member := range snapshot.Manifest.Members {
		if member.VideoID != video || member.VersionID == nil || *member.VersionID != version {
			continue
		}
		if _, ok := access[manifestKey(member)]; !ok {
			break
		}
		answer, err := readAgentAnswer(ctx, tx, owner, run, snapshot, limits)
		if err != nil {
			return "", nil, err
		}
		if answer != nil && answer.Answer != nil {
			return snapshot.Question, answer, nil
		}
		break
	}
	return "", nil, ErrNotFound
}

func (r *Repository) GetAgentRun(ctx context.Context, owner, id string) (AgentRunView, error) {
	var view AgentRunView
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		run, snapshot, limits, err := readRunSnapshot(tx, owner, id)
		if err != nil {
			return err
		}
		if _, err := readManifestMemberAccess(tx, owner, snapshot.Manifest); err != nil {
			return err
		}
		view = AgentRunView{ID: run.ID, Kind: run.Kind, Status: run.Status, WebEnabled: snapshot.WebEnabled,
			Usage: make(map[string]AgentUsage), Evidence: make([]map[string]any, 0)}
		var usage []struct {
			Category string
			AgentUsage
		}
		if err := tx.Raw(`SELECT category, COUNT(*) AS calls, SUM(tokens) AS tokens FROM (
			SELECT CASE WHEN status = 'settled' AND actual_tokens IS NOT NULL THEN 'actual'
				WHEN status = 'settled' THEN 'estimated'
				WHEN status = 'unknown' OR deadline_at <= UTC_TIMESTAMP(6) THEN 'unknown'
				ELSE 'reserved' END AS category, COALESCE(actual_tokens, estimated_tokens) AS tokens
			FROM model_call_reservations WHERE run_id = ? AND owner_id = ?
		) AS calls GROUP BY category`, id, owner).Scan(&usage).Error; err != nil {
			return err
		}
		for _, item := range usage {
			view.Usage[item.Category] = item.AgentUsage
		}
		view.Result, err = readAgentAnswer(ctx, tx, owner, run, snapshot, limits)
		if err != nil || view.Result == nil {
			return err
		}
		for _, cite := range view.Result.AllTranscriptEvidence() {
			view.Evidence = append(view.Evidence, map[string]any{
				"kind": cite.Kind, "video_id": cite.VideoID, "video_title": cite.VideoTitle, "version_id": cite.VersionID,
				"evidence_id": cite.EvidenceID, "start_ms": cite.StartMS, "end_ms": cite.EndMS, "text": cite.Text,
				"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(cite.Text))),
			})
		}
		if view.Result.Collaboration != nil {
			for _, frame := range view.Result.Collaboration.Frames {
				var image struct {
					SHA256        string
					Width, Height int
				}
				err := tx.Table("video_frames").Select("sha256, width, height").
					Where("id = ? AND version_id = ?", frame.FrameID, frame.VersionID).Take(&image).Error
				if err != nil {
					return notFound(err)
				}
				view.Evidence = append(view.Evidence, map[string]any{
					"kind": "frame", "video_id": frame.VideoID, "video_title": frame.VideoTitle, "version_id": frame.VersionID,
					"evidence_id": frame.FrameID, "timestamp_us": frame.TimestampUS, "width": image.Width, "height": image.Height, "sha256": image.SHA256,
					"image_url": "/api/v1/runs/" + id + "/videos/" + frame.VideoID + "/frames/" + frame.FrameID + "/image",
				})
			}
		}
		if extra := view.Result.Additions; extra != nil && len(extra.WebSources) != 0 {
			for _, source := range extra.WebSources {
				view.Evidence = append(view.Evidence, map[string]any{"kind": source.Kind, "run_id": source.RunID,
					"source_id": source.SourceID, "url": source.URL, "title": source.Title,
					"excerpt": source.Excerpt, "fetched_at": source.FetchedAt})
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return AgentRunView{}, err
	}
	return view, nil
}

func readAgentAnswer(ctx context.Context, tx *gorm.DB, owner string, run PreparedRun,
	snapshot runSnapshot, limits RunSearchLimits,
) (*agentservice.TextFactResult, error) {
	var output struct{ Body []byte }
	err := tx.Table("generated_outputs").Select("body").Where("run_id = ? AND kind = 'chat_answer'", run.ID).Take(&output).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result agentservice.TextFactResult
	if err := json.Unmarshal(output.Body, &result); err != nil {
		return nil, err
	}
	if result.RunID != run.ID || result.ExecutionEpoch != run.ExecutionEpoch || result.GraphRevision != run.GraphRevision {
		return nil, ErrNotFound
	}
	if err := verifyTextFactResult(ctx, tx, owner, snapshot.Manifest, limits, result); err != nil {
		if errors.Is(err, agentservice.ErrInvalidRunResult) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if result.Additions != nil && len(result.Additions.WebSources) != 0 {
		access, err := readManifestMemberAccess(tx, owner, snapshot.Manifest)
		if err != nil {
			return nil, err
		}
		if len(access) != len(snapshot.Manifest.Members) {
			return nil, ErrNotFound
		}
	}
	if err := verifyAgentAdditions(tx, owner, snapshot, result); err != nil {
		if errors.Is(err, agentservice.ErrInvalidRunResult) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &result, nil
}

type AgentRunEvent struct {
	RunID          string          `json:"run_id"`
	Seq            uint64          `json:"seq"`
	Type           string          `json:"type" gorm:"column:event_type"`
	ExecutionEpoch uint64          `json:"execution_epoch"`
	Payload        json.RawMessage `json:"payload"`
	CreatedAt      time.Time       `json:"created_at"`
}

func (r *Repository) ReadAgentEvents(ctx context.Context, owner, id string, after uint64) ([]AgentRunEvent, error) {
	events := make([]AgentRunEvent, 0)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, snapshot, _, err := readRunSnapshot(tx, owner, id)
		if err != nil {
			return err
		}
		if _, err := readManifestMemberAccess(tx, owner, snapshot.Manifest); err != nil {
			return err
		}
		return tx.Table("run_events").Where("run_id = ? AND seq > ?", id, after).Order("seq").Limit(100).Find(&events).Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return events, err
}

type ChatMessage struct {
	ID      string `json:"id"`
	Seq     uint64 `json:"seq"`
	Role    string `json:"role"`
	Content string `json:"content" gorm:"column:body"`
	Status  string `json:"status"`
	RunID   string `json:"run_id"`
}

func (r *Repository) ListAgentMessages(ctx context.Context, owner, id string, after uint64, limit int) ([]ChatMessage, uint64, error) {
	if limit < 1 || limit > 100 {
		return nil, 0, ErrInvalidRunInput
	}
	messages := make([]ChatMessage, 0)
	var next uint64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scopeType, err := ownedScopeType(tx, owner, id)
		if err != nil {
			return err
		}
		switch scopeType {
		case "video":
			_, err = readConversation(tx, owner, id)
		case "collection":
			_, err = readCollectionConversation(tx, owner, id)
		default:
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var rows []ChatMessage
		err = tx.Table("messages").Where("conversation_id = ? AND seq > ? AND run_id IS NOT NULL", id, after).
			Order("seq").Limit(limit + 1).Find(&rows).Error
		if err != nil {
			return err
		}
		if len(rows) > limit {
			next = rows[limit-1].Seq
			rows = rows[:limit]
		}
		for _, item := range rows {
			if item.Role == "assistant" {
				run, snapshot, limits, err := readRunSnapshot(tx, owner, item.RunID)
				if errors.Is(err, ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if run.ConversationID != id {
					continue
				}
				answer, err := readAgentAnswer(ctx, tx, owner, run, snapshot, limits)
				if errors.Is(err, ErrNotFound) || err == nil && answer == nil {
					continue
				}
				if err != nil {
					return err
				}
				item.Content = renderAgentMessage(*answer)
			}
			messages = append(messages, item)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return messages, next, err
}
