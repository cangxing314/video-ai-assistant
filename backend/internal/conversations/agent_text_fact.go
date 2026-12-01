package conversations

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/gorm"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/indexing"
)

// ExecuteAgentTextFact runs the stored graph and rechecks its result against one live read snapshot.
func (r *Repository) ExecuteAgentTextFact(ctx context.Context, owner, id string, epoch uint64, client *agentservice.Client) (agentservice.TextFactResult, error) {
	db := r.db.WithContext(ctx)
	if err := requireAgentExecution(db, owner, id, epoch); err != nil {
		return agentservice.TextFactResult{}, err
	}
	handoff, err := r.AgentRunRequest(ctx, owner, id)
	if err != nil {
		return agentservice.TextFactResult{}, err
	}
	if handoff.ExecutionEpoch != epoch {
		return agentservice.TextFactResult{}, ErrRunExecutionChanged
	}
	result, err := client.ExecuteTextFact(ctx, handoff)
	if err != nil {
		return agentservice.TextFactResult{}, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := requireAgentExecution(tx, owner, id, epoch); err != nil {
			return err
		}
		run, snapshot, limits, err := readRunSnapshot(tx, owner, id)
		if err != nil {
			return err
		}
		if run.GraphRevision != handoff.GraphRevision {
			return ErrRunExecutionChanged
		}
		return verifyTextFactResult(ctx, tx, owner, snapshot.Manifest, limits, result)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return agentservice.TextFactResult{}, err
	}
	return result, nil
}

func requireAgentExecution(db *gorm.DB, owner, id string, epoch uint64) error {
	currentOwner, err := activeRunOwner(db, id, epoch)
	if err != nil {
		return err
	}
	if currentOwner != owner {
		return ErrNotFound
	}
	return nil
}

func verifyTextFactResult(ctx context.Context, tx *gorm.DB, owner string, manifest RetrievalManifest, limits RunSearchLimits,
	result agentservice.TextFactResult,
) error {
	access, err := readManifestMemberAccess(tx, owner, manifest)
	if err != nil {
		return err
	}
	coverage := result.Coverage
	if coverage.ConversationID != manifest.ConversationID || len(coverage.Members) != len(access) ||
		coverage.InaccessibleMemberCount != len(manifest.Members)-len(access) {
		return agentservice.ErrInvalidRunResult
	}

	groups := make(map[string][]agentservice.TranscriptCitation)
	seen := make(map[string]bool, len(result.Evidence))
	for _, cite := range result.Evidence {
		if cite.EvidenceID == "" || seen[cite.EvidenceID] {
			return agentservice.ErrInvalidRunResult
		}
		seen[cite.EvidenceID] = true
		groups[cite.VideoID] = append(groups[cite.VideoID], cite)
	}
	position, attempted := 0, 0
	for _, saved := range manifest.Members {
		title, allowed := access[manifestKey(saved)]
		if !allowed {
			continue
		}
		if position >= len(coverage.Members) {
			return agentservice.ErrInvalidRunResult
		}
		member := coverage.Members[position]
		position++
		versionMatches := member.VersionID == nil && saved.VersionID == nil ||
			member.VersionID != nil && saved.VersionID != nil && *member.VersionID == *saved.VersionID
		if member.VideoID != saved.VideoID || member.VideoTitle != title || member.Position != saved.Position ||
			!versionMatches || !validFactCoverage(saved, member, limits) {
			return agentservice.ErrInvalidRunResult
		}
		if member.Status == "searched" || member.Status == "index_unavailable" {
			attempted++
		}
		citations := groups[saved.VideoID]
		expected := member.HitCount
		if result.Answer != nil && result.Collaboration == nil {
			expected = min(expected, 1)
		}
		if len(citations) != expected {
			return agentservice.ErrInvalidRunResult
		}
		if len(citations) > 0 {
			if err := verifyFactCitations(ctx, tx, owner, manifest, saved, title, result.RunID, citations); err != nil {
				return err
			}
		}
		delete(groups, saved.VideoID)
	}
	if position != len(coverage.Members) || attempted > limits.MemberLimit || len(groups) > 0 {
		return agentservice.ErrInvalidRunResult
	}
	if result.Collaboration != nil {
		return verifyAgentCollaboration(tx, owner, manifest, access, result)
	}
	return nil
}

func validFactCoverage(saved RetrievalMember, member agentservice.TextFactMember, limits RunSearchLimits) bool {
	switch {
	case saved.VersionID == nil:
		return member.Status == "no_version" && member.HitCount == 0
	case saved.TranscriptIndex == nil:
		return member.Status == "no_published_index" && member.HitCount == 0
	case member.Status == "searched":
		return member.HitCount >= 0 && member.HitCount <= limits.HitsPerMember
	default:
		return (member.Status == "budget_exhausted" || member.Status == "index_unavailable") && member.HitCount == 0
	}
}

func verifyFactCitations(ctx context.Context, tx *gorm.DB, owner string, manifest RetrievalManifest, member RetrievalMember,
	title, run string, citations []agentservice.TranscriptCitation,
) error {
	if member.VersionID == nil || member.TranscriptIndex == nil {
		return agentservice.ErrInvalidRunResult
	}
	ids := make([]string, 0, len(citations))
	for _, cite := range citations {
		path := "/api/v1/runs/" + run + "/videos/" + member.VideoID + "/evidence/transcript/" + cite.EvidenceID
		if cite.Kind != "transcript" || cite.VersionID != *member.VersionID || cite.VideoTitle != title ||
			cite.StartMS == nil || cite.EndMS == nil || cite.EvidenceURL != path {
			return agentservice.ErrInvalidRunResult
		}
		ids = append(ids, cite.EvidenceID)
	}
	scope := manifestVersionScope(owner, manifest, member)(tx)
	originals, err := indexing.ReadFrozenTranscriptEvidence(ctx, scope, *member.TranscriptIndex, ids)
	if errors.Is(err, indexing.ErrNoPublishedTranscript) {
		return agentservice.ErrInvalidRunResult
	}
	if err != nil {
		return err
	}
	for _, cite := range citations {
		original, ok := originals[cite.EvidenceID]
		if !ok || cite.Text != original.Content || *cite.StartMS != original.StartMS || *cite.EndMS != original.EndMS {
			return agentservice.ErrInvalidRunResult
		}
	}
	return nil
}
