package conversations

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/embedding"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/modelquota"
)

var ErrRunExecutionChanged = errors.New("the run does not have an active execution at this epoch")

// SearchAgentTranscript resolves the owner, scope and limits from the run and rechecks
// the active execution before vector searches and in the final evidence read snapshot.
func (r *Repository) SearchAgentTranscript(ctx context.Context, runID string, epoch uint64, query string,
	tools config.AgentToolsConfig,
) (ManifestTranscriptScopeResult, error) {
	db := r.db.WithContext(ctx)
	owner, err := activeRunOwner(db, runID, epoch)
	if err != nil {
		return ManifestTranscriptScopeResult{}, err
	}
	_, snapshot, limits, err := readRunSnapshot(db, owner, runID)
	if err != nil {
		return ManifestTranscriptScopeResult{}, err
	}
	check := func(tx *gorm.DB) error {
		current, err := activeRunOwner(tx, runID, epoch)
		if err != nil {
			return err
		}
		if current != owner {
			return ErrRunExecutionChanged
		}
		return nil
	}
	options := indexing.TranscriptSearchOptions{
		MilvusEndpoint: tools.MilvusEndpoint, Query: query, Limit: limits.HitsPerMember,
		Embedding: tools.Embedding, Hybrid: tools.TranscriptHybrid,
	}
	if tools.Embedding != nil {
		options.EmbedQuery = r.meteredQueryEmbedding(owner, runID, epoch, tools.Embedding.Model)
	}
	return r.searchManifestScopeTranscript(ctx, owner, snapshot.Manifest, limits.MemberLimit, options, check)
}

var errQueryEmbeddingUnavailable = errors.New("query embedding unavailable")

func (r *Repository) meteredQueryEmbedding(owner, run string, epoch uint64, model string) func(context.Context, *embedding.Client, string) (embedding.Result, error) {
	// All members using this adapter share the same query vector within a tool call.
	var response embedding.Result
	var callErr error
	called := false
	return func(ctx context.Context, client *embedding.Client, query string) (embedding.Result, error) {
		if called {
			return response, callErr
		}
		called = true
		response, callErr = r.embedAgentQuery(ctx, client, owner, run, epoch, model, query)
		return response, callErr
	}
}

func (r *Repository) embedAgentQuery(ctx context.Context, client *embedding.Client, owner, run string, epoch uint64, model, query string) (embedding.Result, error) {
	if r.execution.Quota == nil {
		return embedding.Result{}, errQueryEmbeddingUnavailable
	}
	step := fmt.Sprintf("research:embedding:%x", sha256.Sum256([]byte(model+"\x00"+query)))
	meter := r.execution.Quota.ForRun(owner, run, step, epoch)
	callID, err := meter.Reserve(ctx, model, int64(len(query)+16))
	if errors.Is(err, modelquota.ErrAttemptLost) {
		return embedding.Result{}, ErrRunExecutionChanged
	}
	if err != nil {
		return embedding.Result{}, fmt.Errorf("%w: %w", errQueryEmbeddingUnavailable, err)
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	defer cancel()
	account := func(usage modelquota.Usage, unknown bool) error {
		ledger, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		return meter.Report(ledger, usage, unknown)
	}
	if ctx.Err() != nil {
		zero := int64(0)
		return embedding.Result{}, errors.Join(ctx.Err(), account(modelquota.Usage{Tokens: &zero}, false))
	}
	response, err := client.EmbedWithRequestID(call, query, callID)
	if reportErr := account(response.Usage, errors.Is(err, embedding.ErrResponseUnknown)); reportErr != nil {
		return embedding.Result{}, fmt.Errorf("%w: %w", errQueryEmbeddingUnavailable, reportErr)
	}
	if err != nil {
		return embedding.Result{}, fmt.Errorf("%w: %w", errQueryEmbeddingUnavailable, err)
	}
	return response, ctx.Err()
}

func activeRunOwner(db *gorm.DB, runID string, epoch uint64) (string, error) {
	var run struct {
		OwnerID         string
		Status          string
		ExecutionEpoch  uint64
		CancelRequested bool
		ActiveRunID     *string
		LeaseCurrent    bool
	}
	err := db.Table("runs AS r").
		Select(`r.owner_id, r.status, r.execution_epoch, r.cancel_requested, c.active_run_id,
			(r.lease_expires_at IS NULL OR r.lease_expires_at > UTC_TIMESTAMP(6)) AS lease_current`).
		Joins("JOIN conversations AS c ON c.id = r.conversation_id AND c.owner_id = r.owner_id").
		Joins("JOIN users AS u ON u.id = r.owner_id AND u.status = 'active'").
		Where("r.id = ? AND r.kind IN ('chat','evaluation')", runID).Take(&run).Error
	if err != nil {
		return "", notFound(err)
	}
	if epoch == 0 || run.Status != "running" || run.ExecutionEpoch != epoch || run.CancelRequested || !run.LeaseCurrent ||
		run.ActiveRunID == nil || *run.ActiveRunID != runID {
		return "", ErrRunExecutionChanged
	}
	return run.OwnerID, nil
}
