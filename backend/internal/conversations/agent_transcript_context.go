package conversations

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/indexing"
)

const (
	maxAnswerHits          = 6
	maxAnswerFrames        = 3
	maxContextAnchors      = 2
	maxContextCues         = 12
	maxContextCharacters   = 1800
	maxAnswerCueCharacters = 600
	maxAnswerSources       = 12
)

func (r *Repository) expandAnswerTranscript(ctx context.Context, claim agentClaim, manifest RetrievalManifest,
	anchors []agentservice.TranscriptCitation,
) ([]agentservice.TranscriptCitation, []agentservice.TranscriptCitation, error) {
	if len(anchors) == 0 {
		return anchors, nil, nil
	}
	memberByVideo := make(map[string]RetrievalMember, len(manifest.Members))
	for _, member := range manifest.Members {
		memberByVideo[member.VideoID] = member
	}
	windows := make([][]agentservice.TranscriptCitation, 0, maxContextAnchors)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := requireAgentExecution(tx, claim.OwnerID, claim.ID, claim.ExecutionEpoch); err != nil {
			return err
		}
		access, err := readManifestMemberAccess(tx, claim.OwnerID, manifest)
		if err != nil {
			return err
		}
		for _, anchor := range anchors {
			member := memberByVideo[anchor.VideoID]
			title, allowed := access[manifestKey(member)]
			if !allowed || title != anchor.VideoTitle || member.VersionID == nil || *member.VersionID != anchor.VersionID {
				return agentservice.ErrInvalidRunResult
			}
		}
		for _, anchor := range anchors[:min(len(anchors), maxContextAnchors)] {
			member := memberByVideo[anchor.VideoID]
			if member.TranscriptIndex == nil || member.VersionID == nil || *member.VersionID != anchor.VersionID {
				return agentservice.ErrInvalidRunResult
			}
			scope := manifestVersionScope(claim.OwnerID, manifest, member)(tx)
			rows, err := indexing.ReadFrozenTranscriptWindow(ctx, scope, *member.TranscriptIndex, anchor.EvidenceID)
			if err != nil {
				return err
			}
			window := make([]agentservice.TranscriptCitation, 0, len(rows))
			for _, row := range rows {
				window = append(window, agentservice.TranscriptCitation{
					Kind: "transcript", VideoID: anchor.VideoID, VideoTitle: anchor.VideoTitle, VersionID: anchor.VersionID,
					EvidenceID: row.SegmentID, StartMS: &row.StartMS, EndMS: &row.EndMS, Text: row.Content,
					EvidenceURL: transcriptRunEvidenceURL(claim.ID, anchor.VideoID, row.SegmentID),
				})
			}
			windows = append(windows, window)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	ordered, added := transcriptPromptOrder(anchors, windows)
	return ordered, added, nil
}

func transcriptRunEvidenceURL(run, video, id string) string {
	return "/api/v1/runs/" + run + "/videos/" + video + "/evidence/transcript/" + id
}

func transcriptPromptOrder(anchors []agentservice.TranscriptCitation, windows [][]agentservice.TranscriptCitation) (
	[]agentservice.TranscriptCitation, []agentservice.TranscriptCitation,
) {
	anchorByID := make(map[string]agentservice.TranscriptCitation, len(anchors))
	for _, anchor := range anchors {
		anchorByID[anchor.EvidenceID] = anchor
	}
	seen := make(map[string]bool)
	ordered := make([]agentservice.TranscriptCitation, 0, len(anchors)+maxContextCues)
	var added []agentservice.TranscriptCitation
	var contextCharacters int
	appendUnique := func(cite agentservice.TranscriptCitation) {
		if !seen[cite.EvidenceID] {
			ordered = append(ordered, cite)
			seen[cite.EvidenceID] = true
		}
	}
	for _, window := range windows {
		for _, cite := range window {
			if anchor, ok := anchorByID[cite.EvidenceID]; ok {
				appendUnique(anchor)
				continue
			}
			length := min(utf8.RuneCountInString(strings.TrimSpace(cite.Text)), maxAnswerCueCharacters)
			if !seen[cite.EvidenceID] && length > 0 && len(added) < maxContextCues &&
				contextCharacters+length <= maxContextCharacters {
				added = append(added, cite)
				contextCharacters += length
				appendUnique(cite)
			}
		}
	}
	for _, anchor := range anchors {
		appendUnique(anchor)
	}
	return ordered, added
}

func verifyAnswerContext(tx *gorm.DB, owner string, manifest RetrievalManifest, result agentservice.TextFactResult) error {
	contextCues := result.Additions.TranscriptContext
	if len(contextCues) == 0 {
		return nil
	}
	if len(contextCues) > maxContextCues {
		return agentservice.ErrInvalidRunResult
	}
	seen := make(map[string]bool)
	anchors := make(map[string]string)
	for _, cite := range result.Evidence {
		seen[cite.EvidenceID] = true
		anchors[cite.VideoID] = cite.VideoTitle
	}
	byVideo := make(map[string][]agentservice.TranscriptCitation)
	for _, cite := range contextCues {
		if _, ok := anchors[cite.VideoID]; !ok || seen[cite.EvidenceID] || cite.EvidenceID == "" {
			return agentservice.ErrInvalidRunResult
		}
		seen[cite.EvidenceID] = true
		byVideo[cite.VideoID] = append(byVideo[cite.VideoID], cite)
	}
	for _, member := range manifest.Members {
		if citations := byVideo[member.VideoID]; len(citations) != 0 {
			if err := verifyFactCitations(tx.Statement.Context, tx, owner, manifest, member,
				anchors[member.VideoID], result.RunID, citations); err != nil {
				return err
			}
			delete(byVideo, member.VideoID)
		}
	}
	if len(byVideo) != 0 {
		return agentservice.ErrInvalidRunResult
	}
	return nil
}
