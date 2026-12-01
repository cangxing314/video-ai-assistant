package summary

import (
	"context"
	"database/sql"
	"errors"

	"github.com/go-sql-driver/mysql"

	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/transcript"
)

type SavedResult struct {
	Result
	Reused bool `json:"reused"`
}

type Draft struct {
	ownerID string
	input   Input
	result  Result
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Transaction interface {
	transcript.Reader
	rowReader
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	Commit() error
	Rollback() error
}

const duplicateKey = 1062

func ReadLatestForVersion(ctx context.Context, tx interface {
	transcript.Reader
	rowReader
}, ownerID, versionID string) (Result, error) {
	segments, err := transcript.ReadSegments(ctx, tx, ownerID, versionID)
	if err != nil {
		return Result{}, err
	}
	digest, err := transcript.Digest(segments)
	if err != nil {
		return Result{}, err
	}
	result := Result{VersionID: versionID}
	err = tx.QueryRowContext(ctx, `SELECT input_key, model, prompt_revision, segment_count, summary_text
		FROM transcript_summaries WHERE version_id = ? AND transcript_sha256 = ?
		ORDER BY created_at DESC, input_key DESC LIMIT 1`, versionID, digest).
		Scan(&result.InputKey, &result.Model, &result.PromptRevision, &result.SegmentCount, &result.Summary)
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func (client *Client) PrepareDraft(ctx context.Context, db *sql.DB, ownerID, versionID, expectedInputKey string) (Draft, error) {
	return client.PrepareMeasuredDraft(ctx, db, ownerID, versionID, expectedInputKey, nil)
}

func (client *Client) PrepareMeasuredDraft(ctx context.Context, db *sql.DB, ownerID, versionID, expectedInputKey string, meter *modelquota.Meter) (Draft, error) {
	prepared, err := client.prepareInput(ctx, db, ownerID, versionID, expectedInputKey)
	if err != nil {
		return Draft{}, err
	}
	result, err := readSaved(ctx, db, prepared.input, "")
	if errors.Is(err, sql.ErrNoRows) {
		result, err = client.generate(ctx, prepared, meter)
	}
	if err != nil {
		return Draft{}, err
	}
	return Draft{ownerID: ownerID, input: prepared.input, result: result}, nil
}

func (client *Client) GenerateAndSaveForVersion(ctx context.Context, db *sql.DB, ownerID, versionID, expectedInputKey string) (SavedResult, error) {
	draft, err := client.PrepareDraft(ctx, db, ownerID, versionID, expectedInputKey)
	if err != nil {
		return SavedResult{}, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SavedResult{}, err
	}
	defer tx.Rollback()
	result, err := draft.Store(ctx, tx, ownerID, versionID, draft.input.Key)
	if err != nil {
		return SavedResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SavedResult{}, err
	}
	return result, nil
}

// Store checks the draft against the caller's input and writes within the caller's transaction.
func (draft Draft) Store(ctx context.Context, tx Transaction, ownerID, versionID, inputKey string) (SavedResult, error) {
	input := draft.input
	if ownerID != draft.ownerID || versionID != input.VersionID || inputKey == "" || inputKey != input.Key {
		return SavedResult{}, ErrInputChanged
	}
	segments, err := transcript.LockSegments(ctx, tx, ownerID, versionID)
	if err != nil {
		return SavedResult{}, err
	}
	digest, err := transcript.Digest(segments)
	if err != nil {
		return SavedResult{}, err
	}
	if input.TranscriptSHA256 != digest {
		return SavedResult{}, ErrInputChanged
	}
	result := draft.result
	_, err = tx.ExecContext(ctx, `INSERT INTO transcript_summaries
		(version_id, input_key, transcript_sha256, requested_model, model, prompt_revision, segment_count, summary_text)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, input.VersionID, input.Key, input.TranscriptSHA256, input.RequestedModel,
		result.Model, result.PromptRevision, result.SegmentCount, result.Summary)
	if err == nil {
		return SavedResult{Result: result}, nil
	}
	var sqlErr *mysql.MySQLError
	if !errors.As(err, &sqlErr) || sqlErr.Number != duplicateKey {
		return SavedResult{}, err
	}
	// 调用方可能已经建了读快照。遇到同键记录，用锁定读取刚提交的摘要。
	stored, err := readSaved(ctx, tx, input, " FOR UPDATE")
	if err != nil {
		return SavedResult{}, err
	}
	return SavedResult{Result: stored, Reused: true}, nil
}

func readSaved(ctx context.Context, db rowReader, input Input, lockClause string) (Result, error) {
	result := Result{VersionID: input.VersionID, InputKey: input.Key}
	err := db.QueryRowContext(ctx, `SELECT model, prompt_revision, segment_count, summary_text
		FROM transcript_summaries WHERE version_id = ? AND input_key = ?`+lockClause, input.VersionID, input.Key).
		Scan(&result.Model, &result.PromptRevision, &result.SegmentCount, &result.Summary)
	return result, err
}
