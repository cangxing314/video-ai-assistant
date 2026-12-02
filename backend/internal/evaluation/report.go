package evaluation

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/conversations"
)

type Attempt struct {
	RunID     string     `json:"-"`
	Epoch     uint64     `json:"execution_epoch" gorm:"column:execution_epoch"`
	Status    string     `json:"status"`
	StartedAt time.Time  `json:"started_at"`
	Finished  *time.Time `json:"finished_at" gorm:"column:finished_at"`
}

type HumanScore struct {
	Correct   *bool  `json:"correct"`
	Supported *bool  `json:"evidence_supported"`
	Notes     string `json:"notes"`
}

type Diagnostics struct {
	ReferenceCoverage *float64 `json:"reference_coverage"`
	KeywordMatches    int      `json:"keyword_matches"`
	KeywordTotal      int      `json:"keyword_total"`
	Abstained         bool     `json:"abstained"`
	ExpectedAbstain   bool     `json:"expected_abstain"`
	FrameCount        int      `json:"frame_count"`
	ConflictCount     int      `json:"conflict_count"`
}

type CaseResult struct {
	ID          string                              `json:"id"`
	RunID       string                              `json:"run_id"`
	Case        Case                                `json:"case"`
	Material    conversations.RetrievalMember       `json:"material"`
	Status      string                              `json:"status"`
	ErrorCode   *string                             `json:"error_code"`
	QueueMS     *int64                              `json:"queue_ms"`
	ExecutionMS *int64                              `json:"execution_ms"`
	ToolCalls   int                                 `json:"tool_calls"`
	WebQueries  int                                 `json:"web_queries"`
	Usage       map[string]conversations.AgentUsage `json:"usage"`
	Attempts    []Attempt                           `json:"attempts"`
	Output      *agentservice.TextFactResult        `json:"output"`
	Diagnostics *Diagnostics                        `json:"diagnostics"`
	Human       *HumanScore                         `json:"human"`
}

type Metrics struct {
	Total           int      `json:"total"`
	Reviewed        int      `json:"reviewed"`
	Correct         int      `json:"correct"`
	Supported       int      `json:"evidence_supported"`
	CoverageScored  int      `json:"coverage_scored"`
	CoverageMean    *float64 `json:"coverage_mean"`
	QueueP50MS      *int64   `json:"queue_p50_ms"`
	QueueP95MS      *int64   `json:"queue_p95_ms"`
	ExecutionP50MS  *int64   `json:"execution_p50_ms"`
	ExecutionP95MS  *int64   `json:"execution_p95_ms"`
	ToolCalls       int      `json:"tool_calls"`
	WebQueries      int      `json:"web_queries"`
	ModelCalls      int64    `json:"model_calls"`
	ActualTokens    int64    `json:"actual_tokens"`
	EstimatedTokens int64    `json:"estimated_tokens"`
	UnknownTokens   int64    `json:"unknown_tokens"`
	ReservedTokens  int64    `json:"reserved_tokens"`
}

type Report struct {
	Experiment
	Results []CaseResult `json:"results"`
	Metrics Metrics      `json:"metrics"`
}

type resultRow struct {
	ID, RunID, Status      string
	ErrorCode              *string
	QueuedAt               time.Time
	ToolCalls, WebQueries  int
	Payload, Output, Score []byte
}

func readReport(tx *gorm.DB, owner, id string) (Report, error) {
	experiment, err := readExperiment(tx, owner, id)
	if err != nil {
		return Report{}, err
	}
	var rows []resultRow
	err = tx.Table("eval_results AS er").
		Select(`er.id, ar.id AS run_id, ar.status, ar.created_at AS queued_at, ec.payload, o.body AS output, sc.details AS score,
			(SELECT COUNT(*) FROM run_steps s WHERE s.run_id = ar.id) AS tool_calls,
			(SELECT COUNT(*) FROM run_web_searches ws WHERE ws.run_id = ar.id) AS web_queries,
			(SELECT re.payload->>'$.code' FROM run_events re WHERE re.run_id = ar.id AND re.event_type = 'run.failed'
			 ORDER BY re.seq DESC LIMIT 1) AS error_code`).
		Joins("JOIN runs ar ON ar.id = er.run_id AND ar.owner_id = ?", owner).
		Joins("JOIN eval_cases ec ON ec.id = er.case_id").
		Joins("LEFT JOIN generated_outputs o ON o.run_id = ar.id AND o.kind = 'chat_answer'").
		Joins("LEFT JOIN eval_scores sc ON sc.result_id = er.id AND sc.scorer_revision = ? AND sc.method = 'human' AND sc.metric = 'answer'", experiment.Snapshot.Scorer).
		Where("er.experiment_id = ?", id).Order("ec.ordinal, ec.id").Find(&rows).Error
	if err != nil {
		return Report{}, err
	}
	runIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		runIDs = append(runIDs, row.RunID)
	}
	var attempts []Attempt
	if err := tx.Table("run_attempts").Where("run_id IN ?", runIDs).
		Order("run_id, execution_epoch").Find(&attempts).Error; err != nil {
		return Report{}, err
	}
	byRun := make(map[string][]Attempt)
	for _, attempt := range attempts {
		byRun[attempt.RunID] = append(byRun[attempt.RunID], attempt)
	}
	usage, err := readReportUsage(tx, owner, runIDs)
	if err != nil {
		return Report{}, err
	}
	report := Report{Experiment: experiment, Results: make([]CaseResult, 0, len(rows))}
	for _, row := range rows {
		var item storedCase
		if err := json.Unmarshal(row.Payload, &item); err != nil {
			return Report{}, err
		}
		result := CaseResult{
			ID: row.ID, RunID: row.RunID, Status: row.Status, ErrorCode: row.ErrorCode, Case: item.Case, Material: item.Asset,
			ToolCalls: row.ToolCalls, WebQueries: row.WebQueries, Attempts: byRun[row.RunID], Usage: usage[row.RunID],
		}
		if result.Attempts == nil {
			result.Attempts = []Attempt{}
		}
		if result.Usage == nil {
			result.Usage = map[string]conversations.AgentUsage{}
		}
		if len(result.Attempts) > 0 {
			queue := max(int64(0), result.Attempts[0].StartedAt.Sub(row.QueuedAt).Milliseconds())
			result.QueueMS = &queue
			var execution int64
			complete := true
			for _, attempt := range result.Attempts {
				if attempt.Finished == nil {
					complete = false
				} else {
					execution += max(int64(0), attempt.Finished.Sub(attempt.StartedAt).Milliseconds())
				}
			}
			if complete {
				result.ExecutionMS = &execution
			}
		}
		if len(row.Output) != 0 {
			if err := json.Unmarshal(row.Output, &result.Output); err != nil {
				return Report{}, err
			}
			result.Diagnostics = diagnostics(item.Expected, result.Output)
		}
		if len(row.Score) != 0 {
			if err := json.Unmarshal(row.Score, &result.Human); err != nil {
				return Report{}, err
			}
		}
		report.Results = append(report.Results, result)
	}
	report.Metrics = summarize(report.Results)
	return report, nil
}

func readReportUsage(tx *gorm.DB, owner string, runs []string) (map[string]map[string]conversations.AgentUsage, error) {
	var rows []struct {
		RunID, Category string
		conversations.AgentUsage
	}
	err := tx.Raw(`SELECT run_id, category, COUNT(*) AS calls, SUM(tokens) AS tokens FROM (
		SELECT run_id, CASE WHEN status = 'settled' AND actual_tokens IS NOT NULL THEN 'actual'
		       WHEN status = 'settled' THEN 'estimated'
		       WHEN status = 'unknown' OR deadline_at <= UTC_TIMESTAMP(6) THEN 'unknown'
		       ELSE 'reserved' END AS category, COALESCE(actual_tokens, estimated_tokens) AS tokens
		FROM model_call_reservations WHERE owner_id = ? AND run_id IN ?
	) tagged GROUP BY run_id, category`, owner, runs).Scan(&rows).Error
	usage := make(map[string]map[string]conversations.AgentUsage)
	for _, row := range rows {
		if usage[row.RunID] == nil {
			usage[row.RunID] = make(map[string]conversations.AgentUsage)
		}
		usage[row.RunID][row.Category] = row.AgentUsage
	}
	return usage, err
}

func (r *Repository) Report(ctx context.Context, owner, id string) (Report, error) {
	var report Report
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		report, err = readReport(tx, owner, id)
		return err
	}, readSnapshot)
	return report, err
}

func (r *Repository) Review(ctx context.Context, owner, experiment, result string, score HumanScore) error {
	if score.Correct == nil || score.Supported == nil || len([]rune(score.Notes)) > 4000 {
		return InvalidInput("provide correctness and evidence support with reviewer notes up to 4000 characters")
	}
	raw, err := json.Marshal(score)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		view, err := readExperiment(tx, owner, experiment)
		if err != nil {
			return err
		}
		var row struct{ ID string }
		err = tx.Table("eval_results AS er").Select("er.id").
			Joins("JOIN runs ar ON ar.id = er.run_id AND ar.owner_id = ?", owner).
			Where("er.id = ? AND er.experiment_id = ? AND ar.status IN ('succeeded','partially_succeeded')", result, experiment).
			Take(&row).Error
		if err != nil {
			return notFound(err)
		}
		value := 0
		if *score.Correct {
			value = 1
		}
		return tx.Table("eval_scores").Clauses(clause.OnConflict{DoUpdates: clause.AssignmentColumns([]string{"details", "score"})}).
			Create(map[string]any{"id": uuid.NewString(), "result_id": result, "scorer_revision": view.Snapshot.Scorer,
				"method": "human", "metric": "answer", "details": string(raw), "score": value}).Error
	})
}

type Comparison struct {
	Reports     []Report `json:"reports"`
	Controlled  bool     `json:"controlled"`
	Differences []string `json:"differences"`
}

func (r *Repository) Compare(ctx context.Context, owner string, ids []string) (Comparison, error) {
	if len(ids) < 2 || len(ids) > 4 {
		return Comparison{}, InvalidInput("choose 2 to 4 experiments")
	}
	seen := make(map[string]bool)
	for _, id := range ids {
		if seen[id] {
			return Comparison{}, InvalidInput("choose distinct experiments")
		}
		seen[id] = true
	}
	result := Comparison{Reports: make([]Report, 0, len(ids)), Differences: []string{}, Controlled: true}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, id := range ids {
			report, err := readReport(tx, owner, id)
			if err != nil {
				return err
			}
			result.Reports = append(result.Reports, report)
		}
		base := result.Reports[0].Snapshot
		for _, report := range result.Reports[1:] {
			current := report.Snapshot
			if base.DatasetVersionID != current.DatasetVersionID || base.DatasetSHA256 != current.DatasetSHA256 ||
				base.Split != current.Split || base.Scorer != current.Scorer {
				return ErrIncomparable
			}
			for _, diff := range []struct {
				name    string
				changed bool
			}{
				{"agent_mode", base.AgentMode != current.AgentMode},
				{"visual_enabled", base.VisualEnabled != current.VisualEnabled},
				{"web_enabled", base.WebEnabled != current.WebEnabled},
				{"runtime", base.Profile != current.Profile || base.Search != current.Search || base.ToolCalls != current.ToolCalls},
			} {
				if diff.changed && !slices.Contains(result.Differences, diff.name) {
					result.Differences = append(result.Differences, diff.name)
				}
			}
		}
		result.Controlled = len(result.Differences) <= 1 && !slices.Contains(result.Differences, "runtime")
		return nil
	}, readSnapshot)
	return result, err
}

func WriteCSV(target io.Writer, report Report) error {
	writer := csv.NewWriter(target)
	if err := writer.Write([]string{"experiment_id", "dataset_version", "dataset_sha256", "mode", "graph", "scorer", "runtime",
		"case_id", "split", "provenance", "result_status", "error_code", "video_version", "run_id", "attempts", "queue_ms", "execution_ms",
		"tool_calls", "web_queries", "actual_tokens", "estimated_tokens", "unknown_tokens", "reserved_tokens", "reference_coverage",
		"human_correct", "human_evidence_supported", "human_notes", "rubric", "answer"}); err != nil {
		return err
	}
	for _, item := range report.Results {
		notes, correct, supported, answer, coverage := "", "", "", "", ""
		if item.Human != nil && item.Human.Correct != nil && item.Human.Supported != nil {
			notes, correct, supported = item.Human.Notes, strconv.FormatBool(*item.Human.Correct), strconv.FormatBool(*item.Human.Supported)
		}
		if item.Output != nil && item.Output.Answer != nil {
			parts := []string{item.Output.Answer.Message}
			for _, excerpt := range item.Output.Answer.Excerpts {
				parts = append(parts, excerpt.Text)
			}
			answer = strings.Join(parts, "\n")
		}
		if item.Diagnostics != nil && item.Diagnostics.ReferenceCoverage != nil {
			coverage = strconv.FormatFloat(*item.Diagnostics.ReferenceCoverage, 'f', 4, 64)
		}
		now := report.Snapshot
		fields := []string{report.ID, report.DatasetVersionID, now.DatasetSHA256, now.AgentMode, now.GraphRevision, now.Scorer, now.Profile.ID,
			item.Case.Key, item.Case.Split, item.Case.Provenance, item.Status, optionalString(item.ErrorCode), optionalString(item.Material.VersionID),
			item.RunID, strconv.Itoa(len(item.Attempts)), optionalInt(item.QueueMS), optionalInt(item.ExecutionMS),
			strconv.Itoa(item.ToolCalls), strconv.Itoa(item.WebQueries),
			strconv.FormatInt(item.Usage["actual"].Tokens, 10), strconv.FormatInt(item.Usage["estimated"].Tokens, 10),
			strconv.FormatInt(item.Usage["unknown"].Tokens, 10), strconv.FormatInt(item.Usage["reserved"].Tokens, 10),
			coverage, correct, supported, notes, item.Case.Expected.Rubric, answer}
		for i, field := range fields {
			if trimmed := strings.TrimSpace(field); trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
				fields[i] = "'" + field
			}
		}
		if err := writer.Write(fields); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func optionalInt(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value, 10)
}
