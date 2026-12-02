package notes

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/tasks"
)

const (
	rewriteSelection  = "rewrite_selection"
	regenerateChapter = "regenerate_chapter"
	proposalRevision  = "note-proposal-v1"
)

type ProposalInput struct {
	Kind        string `json:"kind"`
	ChapterID   string `json:"chapter_id"`
	Revision    uint64 `json:"revision"`
	StartOffset *int   `json:"start_offset,omitempty"`
	EndOffset   *int   `json:"end_offset,omitempty"`
	Instruction string `json:"instruction,omitempty"`
}

type Proposal struct {
	ID                  string  `json:"id"`
	NoteID              string  `json:"note_id"`
	Kind                string  `json:"kind"`
	ChapterID           string  `json:"chapter_id"`
	BaseRevision        uint64  `json:"base_revision"`
	Status              string  `json:"status"`
	StartOffset         int     `json:"start_offset"`
	EndOffset           int     `json:"end_offset"`
	OriginalMarkdown    string  `json:"original_markdown"`
	ReplacementMarkdown string  `json:"replacement_markdown"`
	SourceType          string  `json:"source_type"`
	ErrorCode           *string `json:"error_code,omitempty"`
	AppliedRevision     *uint64 `json:"applied_revision,omitempty"`
}

func (r *Repository) CreateProposal(ctx context.Context, owner, id, key string, input ProposalInput) (Proposal, error) {
	if err := idempotency.Validate(key); err != nil {
		return Proposal{}, err
	}
	input.Instruction = strings.TrimSpace(input.Instruction)
	if input.Revision == 0 || !utf8.ValidString(input.Instruction) || utf8.RuneCountInString(input.Instruction) > 1000 ||
		(input.Kind != rewriteSelection && input.Kind != regenerateChapter) ||
		(input.Kind == rewriteSelection && (input.StartOffset == nil || input.EndOffset == nil)) ||
		(input.Kind == regenerateChapter && (input.StartOffset != nil || input.EndOffset != nil)) {
		return Proposal{}, ErrInvalidInput
	}
	request, err := json.Marshal(input)
	if err != nil {
		return Proposal{}, err
	}
	digest := idempotency.Digest(append([]byte(id+"\x00"), request...))
	const scope = "note.proposal.create"
	var result Proposal
	var modelInput, chapterMarkdown string
	var existing bool
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := readDraft(tx, owner, id, true)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		previous, err := idempotency.Lookup(tx, owner, scope, key, digest, now)
		if err != nil {
			return err
		}
		if previous != "" {
			existing = true
			result, err = readProposal(tx, id, previous)
			return err
		}
		if current.Revision != input.Revision {
			return RevisionConflict{current.Revision}
		}
		region, chapter, err := targetChapter(current, input.ChapterID)
		if err != nil {
			return err
		}
		if (input.Kind == rewriteSelection || input.Instruction != "") && (r.model == nil || r.quota == nil) {
			return ErrModelUnavailable
		}
		body := current.BodyMarkdown[region.start:region.end]
		result = Proposal{ID: uuid.NewString(), NoteID: id, Kind: input.Kind, ChapterID: input.ChapterID,
			BaseRevision: input.Revision, Status: "generating", SourceType: "source_grounded", EndOffset: utf8.RuneCountInString(body),
			OriginalMarkdown: body}
		if input.Kind == rewriteSelection {
			result.StartOffset, result.EndOffset = *input.StartOffset, *input.EndOffset
			picked, valid := selection(body, result.StartOffset, result.EndOffset)
			if !valid || result.EndOffset-result.StartOffset > maxProse ||
				strings.TrimSpace(body[picked.start:picked.end]) == "" {
				return ErrInvalidInput
			}
			result.OriginalMarkdown = body[picked.start:picked.end]
		}
		chapterMarkdown = renderChapter(current.ID, chapter)
		useModel := r.model != nil && r.quota != nil
		if useModel {
			result.SourceType = "supplementary_explanation"
			text := []rune(result.OriginalMarkdown)
			source := []rune(chapterMarkdown)
			payload, err := json.Marshal(map[string]string{"kind": input.Kind, "instruction": input.Instruction,
				"text": string(text[:min(maxProse, len(text))]), "chapter_evidence": string(source[:min(4000, len(source))])})
			if err != nil {
				return err
			}
			modelInput = string(payload)
		}
		if err := tx.Table("runs").Create(map[string]any{
			"id": result.ID, "owner_id": owner, "version_id": current.VersionID, "kind": "note", "status": "running",
			"execution_epoch": 1, "graph_revision": proposalRevision, "input_snapshot": string(request), "limits": `{"model_calls":1}`,
			"lease_expires_at": gorm.Expr("TIMESTAMPADD(SECOND, 30, UTC_TIMESTAMP(6))"),
		}).Error; err != nil {
			return err
		}
		if err := tx.Table("run_attempts").Create(map[string]any{
			"run_id": result.ID, "execution_epoch": 1, "graph_revision": proposalRevision,
		}).Error; err != nil {
			return err
		}
		if err := tx.Table("note_proposals").Create(&result).Error; err != nil {
			return err
		}
		return idempotency.Remember(tx, owner, scope, key, digest, result.ID, now)
	})
	if err != nil || existing {
		return result, err
	}
	replacement := chapterMarkdown
	var code string
	if modelInput != "" {
		meter := r.quota.ForRun(owner, result.ID, "note:proposal", 1)
		text, err := r.model.RewriteNote(ctx, modelInput, meter)
		switch {
		case errors.Is(err, modelquota.ErrQuotaExceeded), errors.Is(err, modelquota.ErrPendingUsage):
			code = "MODEL_QUOTA_LIMITED"
		case err != nil || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > maxProse:
			code = "NOTE_GENERATION_FAILED"
		case result.Kind == rewriteSelection:
			replacement = "**模型改写** " + escapeMarkdown(oneLine(text))
		default:
			heading, sources, _ := strings.Cut(chapterMarkdown, "\n\n")
			replacement = heading + "\n\n**模型整理** " + escapeMarkdown(oneLine(text)) + "\n\n" + sources
		}
	}
	if code != "" {
		replacement = ""
	}
	return r.completeProposal(ctx, owner, result, replacement, code)
}

func (r *Repository) completeProposal(ctx context.Context, owner string, result Proposal, replacement, code string) (Proposal, error) {
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := r.db.WithContext(save).Transaction(func(tx *gorm.DB) error {
		if _, err := readDraft(tx, owner, result.NoteID, true); err != nil {
			return err
		}
		runStatus := "succeeded"
		result.Status = "ready"
		if code != "" {
			result.Status, runStatus = "failed", "failed"
			result.ErrorCode = &code
		}
		write := tx.Table("runs").Where("id = ? AND kind = 'note' AND status = 'running' AND execution_epoch = 1 AND lease_expires_at > UTC_TIMESTAMP(6)", result.ID).
			UpdateColumns(map[string]any{"status": runStatus, "finished_at": gorm.Expr("UTC_TIMESTAMP(6)"), "lease_expires_at": nil})
		if write.Error != nil {
			return write.Error
		}
		if write.RowsAffected != 1 {
			return ErrProposalNotReady
		}
		if err := tx.Table("run_attempts").Where("run_id = ? AND execution_epoch = 1", result.ID).
			UpdateColumns(map[string]any{"status": runStatus, "finished_at": gorm.Expr("UTC_TIMESTAMP(6)")}).Error; err != nil {
			return err
		}
		result.ReplacementMarkdown = replacement
		return tx.Table("note_proposals").Where("id = ? AND status = 'generating'", result.ID).UpdateColumns(map[string]any{
			"status": result.Status, "replacement_markdown": replacement, "error_code": result.ErrorCode,
		}).Error
	})
	return result, err
}

func (r *Repository) GetProposal(ctx context.Context, owner, id, proposalID string) (Proposal, error) {
	var result Proposal
	_, err := r.transaction(ctx, true, func(tx *gorm.DB) (Note, error) {
		if _, err := readDraft(tx, owner, id, false); err != nil {
			return Note{}, err
		}
		var err error
		result, err = readProposal(tx, id, proposalID)
		return Note{}, err
	})
	return result, err
}

func (r *Repository) ApplyProposal(ctx context.Context, owner, id, proposalID string, revision uint64) (Note, error) {
	if revision == 0 {
		return Note{}, ErrInvalidInput
	}
	return r.transaction(ctx, false, func(tx *gorm.DB) (Note, error) {
		current, err := readDraft(tx, owner, id, true)
		if err != nil {
			return Note{}, err
		}
		proposal, err := readProposal(tx, id, proposalID)
		if err != nil {
			return Note{}, err
		}
		if proposal.Status == "applied" && proposal.BaseRevision == revision {
			return renderDraft(ctx, tx, owner, current)
		}
		if proposal.Status != "ready" {
			return Note{}, ErrProposalNotReady
		}
		if current.Revision != revision || proposal.BaseRevision != revision {
			return Note{}, RevisionConflict{current.Revision}
		}
		region, _, err := targetChapter(current, proposal.ChapterID)
		if err != nil {
			return Note{}, err
		}
		body := current.BodyMarkdown[region.start:region.end]
		picked, valid := selection(body, proposal.StartOffset, proposal.EndOffset)
		if !valid || body[picked.start:picked.end] != proposal.OriginalMarkdown {
			return Note{}, RevisionConflict{current.Revision}
		}
		replacement := body[:picked.start] + proposal.ReplacementMarkdown + body[picked.end:]
		if region.end < len(current.BodyMarkdown) && !strings.HasSuffix(replacement, "\n") {
			replacement += "\n"
		}
		current.BodyMarkdown = current.BodyMarkdown[:region.start] + replacement + current.BodyMarkdown[region.end:]
		if _, err := chapterRanges(current.BodyMarkdown, current.baseline); err != nil {
			return Note{}, err
		}
		if err := publishDraft(tx, &current); err != nil {
			return Note{}, err
		}
		if err := tx.Table("note_proposals").Where("id = ? AND status = 'ready'", proposalID).
			UpdateColumns(map[string]any{"status": "applied", "applied_revision": current.Revision}).Error; err != nil {
			return Note{}, err
		}
		return renderDraft(ctx, tx, owner, current)
	})
}

func readProposal(tx *gorm.DB, note, id string) (Proposal, error) {
	var row struct {
		Proposal
		Expired bool
	}
	err := tx.Table("note_proposals AS p").Select("p.*, (p.status = 'generating' AND r.lease_expires_at <= UTC_TIMESTAMP(6)) AS expired").
		Joins("JOIN runs r ON r.id = p.id").Where("p.note_id = ? AND p.id = ?", note, id).Take(&row).Error
	if row.Expired {
		code := "NOTE_GENERATION_EXPIRED"
		row.Status, row.ErrorCode = "failed", &code
	}
	return row.Proposal, notFound(err)
}

func targetChapter(current draft, id string) (chapterRange, tasks.NoteChapter, error) {
	regions, err := chapterRanges(current.BodyMarkdown, current.baseline)
	if err != nil {
		return chapterRange{}, tasks.NoteChapter{}, err
	}
	for i, chapter := range current.baseline.Chapters {
		if chapter.ID == id {
			return regions[i], chapter, nil
		}
	}
	return chapterRange{}, tasks.NoteChapter{}, ErrNotFound
}
