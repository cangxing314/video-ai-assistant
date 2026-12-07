package conversations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/weblookup"
)

var errWebScopeUnavailable = errors.New("web lookup requires the whole saved run scope to be accessible")
var errInsufficientAnswerEvidence = errors.New("model did not find evidence that answers the question")

func (r *Repository) enrichAgentResult(ctx context.Context, claim agentClaim, result *agentservice.TextFactResult) error {
	_, snapshot, _, err := readRunSnapshot(r.db.WithContext(ctx), claim.OwnerID, claim.ID)
	if err != nil {
		return err
	}
	if result.Answer == nil && !snapshot.WebEnabled {
		return nil
	}
	extra := &agentservice.AnswerAdditions{WebStatus: "disabled", SupplementStatus: "unavailable"}
	if snapshot.WebEnabled {
		query := weblookup.Query(snapshot.Question)
		if err := r.lookupAgentWeb(ctx, claim, query, extra); err != nil {
			return err
		}
	}
	result.WebLookup = nil
	if r.execution.Model != nil && r.execution.Quota != nil && result.Answer != nil {
		if err := requireAgentExecution(r.db.WithContext(ctx), claim.OwnerID, claim.ID, claim.ExecutionEpoch); err != nil {
			return err
		}
		transcript := result.Evidence[:min(len(result.Evidence), maxAnswerHits)]
		frames := []agentservice.FrameCitation(nil)
		if result.Collaboration != nil {
			frames = result.Collaboration.Frames[:min(len(result.Collaboration.Frames), maxAnswerFrames)]
		}
		if r.execution.TranscriptContext {
			transcript, extra.TranscriptContext, err = r.expandAnswerTranscript(ctx, claim, snapshot.Manifest, transcript)
			if err != nil {
				return err
			}
		}
		meter := r.execution.Quota.ForRun(claim.OwnerID, claim.ID, "organizer:supplement", claim.ExecutionEpoch)
		explanation, err := enrichWithEvidence(ctx, r.execution.Model, snapshot.Question, transcript, frames, extra, meter)
		switch {
		case errors.Is(err, modelquota.ErrAttemptLost):
			return ErrRunExecutionChanged
		case errors.Is(err, modelquota.ErrQuotaExceeded), errors.Is(err, modelquota.ErrPendingUsage):
			extra.SupplementStatus = "quota_limited"
		case errors.Is(err, errInsufficientAnswerEvidence):
			extra.SupplementStatus = agentservice.SupplementInsufficientEvidence
		case err != nil:
			extra.SupplementStatus = "failed"
		case explanation == "":
			extra.SupplementStatus = "skipped"
		default:
			extra.SupplementStatus, extra.Supplement = "completed", explanation
		}
	}
	if result.Collaboration != nil {
		appendConflictClaims(extra, result.Collaboration)
	}
	result.Additions = extra
	return ctx.Err()
}

// appendConflictClaims makes a detected subtitle/frame disagreement visible in the
// answer itself. The model may otherwise cite only the transcript and silently drop
// the on-screen value even though both sources were retrieved and verified.
func appendConflictClaims(extra *agentservice.AnswerAdditions, report *agentservice.CollaborationReport) {
	if extra == nil || report == nil || len(report.Conflicts) == 0 {
		return
	}
	frames := make(map[string]string, len(report.Frames))
	for _, frame := range report.Frames {
		frames[frame.AnalysisID] = frame.FrameID
	}
	seen := make(map[string]bool)
	for _, conflict := range report.Conflicts {
		frameID, ok := frames[conflict.FrameAnalysisID]
		if !ok || len(extra.Claims) >= 3 {
			continue
		}
		text := fmt.Sprintf("The narration says %s, while the on-screen frame shows %s.",
			conflict.SubtitleValue, conflict.VisualValue)
		if seen[text] {
			continue
		}
		seen[text] = true
		sources := []agentservice.AnswerSource{
			{Kind: "transcript", ID: conflict.SubtitleEvidenceID},
			{Kind: "frame", ID: frameID},
		}
		extra.Claims = append(extra.Claims, agentservice.AnswerClaim{Text: text, Sources: sources})
		for _, source := range sources {
			if !slices.Contains(extra.AnswerSources, source) {
				extra.AnswerSources = append(extra.AnswerSources, source)
			}
		}
		if strings.TrimSpace(extra.Supplement) == "" {
			extra.Supplement = text
		} else {
			extra.Supplement += "\n" + text
		}
		extra.SupplementStatus = "completed"
	}
}

func enrichWithEvidence(ctx context.Context, model *summary.Client, question string, transcript []agentservice.TranscriptCitation,
	frames []agentservice.FrameCitation, extra *agentservice.AnswerAdditions, meter *modelquota.Meter) (string, error) {
	var inputs []summary.AnswerExcerpt
	var sources []agentservice.AnswerSource
	add := func(kind, id, text string, limit int) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		ref := agentservice.AnswerSource{Kind: kind, ID: id}
		for _, existing := range sources {
			if existing == ref {
				return
			}
		}
		characters := []rune(text)
		inputs = append(inputs, summary.AnswerExcerpt{ID: len(inputs) + 1, Kind: kind, Text: string(characters[:min(len(characters), limit)])})
		sources = append(sources, ref)
	}
	for _, item := range transcript {
		add("transcript", item.EvidenceID, item.Text, maxAnswerCueCharacters)
	}
	for _, frame := range frames {
		if frame.Uncertain {
			continue
		}
		add("frame", frame.FrameID, frame.Text, maxAnswerCueCharacters)
	}
	for _, page := range extra.WebSources {
		add("web", page.SourceID, page.Excerpt, 1000)
	}
	if len(inputs) == 0 {
		return model.Explain(ctx, question, meter)
	}
	claims, err := model.AnswerFromEvidence(ctx, question, inputs, meter)
	if err != nil {
		return "", err
	}
	if len(claims) == 0 {
		return "", errInsufficientAnswerEvidence
	}
	texts := make([]string, 0, len(claims))
	seen := make(map[agentservice.AnswerSource]bool)
	for _, claim := range claims {
		saved := agentservice.AnswerClaim{Text: claim.Text}
		for _, id := range claim.Sources {
			ref := sources[id-1]
			saved.Sources = append(saved.Sources, ref)
			if !seen[ref] {
				extra.AnswerSources = append(extra.AnswerSources, ref)
				seen[ref] = true
			}
		}
		texts = append(texts, claim.Text)
		extra.Claims = append(extra.Claims, saved)
	}
	return strings.Join(texts, "\n"), nil
}

func (r *Repository) authorizeAgentWeb(db *gorm.DB, claim agentClaim) error {
	if err := requireAgentExecution(db, claim.OwnerID, claim.ID, claim.ExecutionEpoch); err != nil {
		return err
	}
	_, snapshot, _, err := readRunSnapshot(db, claim.OwnerID, claim.ID)
	if err != nil {
		return err
	}
	if !snapshot.WebEnabled {
		return ErrRunExecutionChanged
	}
	access, err := readManifestMemberAccess(db, claim.OwnerID, snapshot.Manifest)
	if err != nil {
		return err
	}
	if len(access) != len(snapshot.Manifest.Members) {
		return errWebScopeUnavailable
	}
	return nil
}

func (r *Repository) lookupAgentWeb(ctx context.Context, claim agentClaim, query string, extra *agentservice.AnswerAdditions) error {
	authorize := func(call context.Context) error {
		return r.authorizeAgentWeb(r.db.WithContext(call), claim)
	}
	status := "started"
	if r.execution.Web == nil {
		status = "unavailable"
	}
	if query == "" {
		status = "skipped"
	}
	db := r.db.WithContext(ctx)
	err := db.Transaction(func(tx *gorm.DB) error {
		if _, err := lockAgentExecution(tx, claim); err != nil {
			return err
		}
		if err := r.authorizeAgentWeb(tx, claim); err != nil {
			if !errors.Is(err, errWebScopeUnavailable) {
				return err
			}
			status = "unavailable"
		}
		var calls int64
		if err := tx.Table("run_web_searches").Where("run_id = ? AND dispatched_at IS NOT NULL", claim.ID).Count(&calls).Error; err != nil {
			return err
		}
		if calls >= 2 && status == "started" {
			status = "failed"
		}
		record := map[string]any{
			"run_id": claim.ID, "execution_epoch": claim.ExecutionEpoch, "query": query, "status": status,
		}
		if status == "started" {
			record["dispatched_at"] = gorm.Expr("UTC_TIMESTAMP(6)")
		}
		return tx.Table("run_web_searches").Create(record).Error
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	extra.WebStatus = status
	if status != "started" {
		return nil
	}
	pages, status, err := r.execution.Web.Lookup(ctx, query, authorize)
	if errors.Is(err, errWebScopeUnavailable) {
		pages, status, err = nil, "unavailable", nil
	}
	if err != nil {
		return err
	}
	extra.WebStatus = status
	return db.Transaction(func(tx *gorm.DB) error {
		if _, err := lockAgentExecution(tx, claim); err != nil {
			return err
		}
		if err := r.authorizeAgentWeb(tx, claim); err != nil {
			if !errors.Is(err, errWebScopeUnavailable) {
				return err
			}
			pages, status, extra.WebStatus = nil, "unavailable", "unavailable"
		}
		if err := tx.Table("run_web_searches").Where("run_id = ? AND execution_epoch = ?", claim.ID, claim.ExecutionEpoch).
			UpdateColumn("status", status).Error; err != nil {
			return err
		}
		for _, page := range pages {
			sourceID := uuid.NewString()
			if err := tx.Table("web_sources").Create(map[string]any{
				"id": sourceID, "run_id": claim.ID, "execution_epoch": claim.ExecutionEpoch,
				"url": page.URL, "title": page.Title, "excerpt": page.Excerpt, "fetched_at": page.FetchedAt,
			}).Error; err != nil {
				return err
			}
			extra.WebSources = append(extra.WebSources, agentservice.WebSource{Kind: "web", RunID: claim.ID,
				SourceID: sourceID, URL: page.URL, Title: page.Title, Excerpt: page.Excerpt, FetchedAt: page.FetchedAt})
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func verifyAgentAdditions(tx *gorm.DB, owner string, snapshot runSnapshot, result agentservice.TextFactResult) error {
	extra := result.Additions
	if extra == nil {
		if snapshot.WebEnabled {
			return agentservice.ErrInvalidRunResult
		}
		return nil
	}
	switch extra.WebStatus {
	case "disabled", "skipped", "unavailable", "no_results", "failed", "partial", "completed":
	default:
		return agentservice.ErrInvalidRunResult
	}
	switch extra.SupplementStatus {
	case "unavailable", "skipped", "quota_limited", "failed", "completed", agentservice.SupplementInsufficientEvidence:
	default:
		return agentservice.ErrInvalidRunResult
	}
	if (extra.WebStatus == "disabled") == snapshot.WebEnabled || len(extra.WebSources) > 3 ||
		(extra.WebStatus == "completed" || extra.WebStatus == "partial") != (len(extra.WebSources) != 0) {
		return agentservice.ErrInvalidRunResult
	}
	if snapshot.WebEnabled {
		var stored struct{ Status string }
		err := tx.Table("run_web_searches").Select("status").
			Where("run_id = ? AND execution_epoch = ?", result.RunID, result.ExecutionEpoch).Take(&stored).Error
		if err != nil {
			return notFound(err)
		}
		if stored.Status != extra.WebStatus {
			return agentservice.ErrInvalidRunResult
		}
	}
	seen := make(map[string]bool)
	for _, source := range extra.WebSources {
		var saved WebSource
		err := tx.Table("web_sources").Select("id, run_id, url, title, excerpt, fetched_at").
			Where("id = ? AND run_id = ? AND execution_epoch = ?", source.SourceID, result.RunID, result.ExecutionEpoch).Take(&saved).Error
		if err != nil {
			return notFound(err)
		}
		if seen[source.SourceID] || source.Kind != "web" || saved.RunID != source.RunID || saved.URL != source.URL ||
			saved.Title != source.Title || saved.Excerpt != source.Excerpt || !saved.FetchedAt.Equal(source.FetchedAt) {
			return agentservice.ErrInvalidRunResult
		}
		seen[source.SourceID] = true
	}
	if (extra.SupplementStatus == "completed") != (strings.TrimSpace(extra.Supplement) != "") {
		return agentservice.ErrInvalidRunResult
	}
	allowed := make(map[agentservice.AnswerSource]bool)
	if err := verifyAnswerContext(tx, owner, snapshot.Manifest, result); err != nil {
		return err
	}
	for _, item := range result.AllTranscriptEvidence() {
		allowed[agentservice.AnswerSource{Kind: "transcript", ID: item.EvidenceID}] = true
	}
	if result.Collaboration != nil {
		for _, frame := range result.Collaboration.Frames {
			allowed[agentservice.AnswerSource{Kind: "frame", ID: frame.FrameID}] = true
		}
	}
	for _, page := range extra.WebSources {
		allowed[agentservice.AnswerSource{Kind: "web", ID: page.SourceID}] = true
	}
	if len(extra.AnswerSources) > maxAnswerSources || (len(extra.AnswerSources) > 0 && extra.SupplementStatus != "completed") {
		return agentservice.ErrInvalidRunResult
	}
	for _, source := range extra.AnswerSources {
		if !allowed[source] {
			return agentservice.ErrInvalidRunResult
		}
		delete(allowed, source)
	}
	if !validAnswerClaims(extra) {
		return agentservice.ErrInvalidRunResult
	}
	return nil
}

func validAnswerClaims(extra *agentservice.AnswerAdditions) bool {
	if len(extra.Claims) == 0 {
		return true
	}
	if extra.SupplementStatus != "completed" || len(extra.Claims) > 3 || utf8.RuneCountInString(extra.Supplement) > 2000 {
		return false
	}
	all := make(map[agentservice.AnswerSource]bool)
	for _, ref := range extra.AnswerSources {
		all[ref] = true
	}
	cited := make(map[agentservice.AnswerSource]bool)
	texts := make([]string, 0, len(extra.Claims))
	for _, claim := range extra.Claims {
		if strings.TrimSpace(claim.Text) == "" || len(claim.Sources) == 0 {
			return false
		}
		seen := make(map[agentservice.AnswerSource]bool)
		for _, ref := range claim.Sources {
			if !all[ref] || seen[ref] {
				return false
			}
			cited[ref] = true
			seen[ref] = true
		}
		texts = append(texts, claim.Text)
	}
	return len(cited) == len(all) && strings.Join(texts, "\n") == extra.Supplement
}
