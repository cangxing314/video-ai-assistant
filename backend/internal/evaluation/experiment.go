package evaluation

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/paging"
	"videoassistant/backend/internal/summary"
)

const ScorerRevision = "evidence-ranges-v2"
const toolRevision = "existing-transcript-and-frame-tools-v1"

type Profile struct {
	ID                 string `json:"id"`
	TextModel          string `json:"text_model"`
	Embedding          string `json:"embedding"`
	EmbeddingDimension int    `json:"embedding_dimension"`
	ToolRevision       string `json:"tool_revision"`
	ModelCalls         int64  `json:"model_calls"`
	WebConfigured      bool   `json:"web_configured"`
}

func NewProfile(tools config.AgentToolsConfig, model *summary.Client, limits config.ModelQuotaConfig) Profile {
	profile := Profile{TextModel: model.ExplanationProfile(), Embedding: "disabled",
		ToolRevision: toolRevision, ModelCalls: limits.RunCalls, WebConfigured: tools.WebSearchKey != ""}
	if tools.TranscriptHybrid {
		profile.ToolRevision = indexing.TranscriptHybridRevision
	}
	if tools.TranscriptContext {
		profile.ToolRevision += "+" + indexing.TranscriptContextRevision
	}
	embeddingBase := ""
	if tools.Embedding != nil {
		profile.Embedding = tools.Embedding.Model
		profile.EmbeddingDimension = tools.Embedding.Dimension
		embeddingBase = tools.Embedding.BaseURL
	}
	raw, _ := json.Marshal([]any{profile, tools.AgentBaseURL, tools.MilvusEndpoint, embeddingBase, limits})
	profile.ID = idempotency.Digest(raw)
	return profile
}

func (r *Repository) Capabilities() (Profile, bool) { return r.profile, r.enabled }

type ExperimentInput struct {
	DatasetVersionID string `json:"dataset_version_id"`
	AgentMode        string `json:"agent_mode"`
	Split            string `json:"split,omitempty"`
	VisualEnabled    bool   `json:"visual_enabled"`
	WebEnabled       bool   `json:"web_enabled"`
}

type Snapshot struct {
	ExperimentInput
	DatasetSHA256 string                        `json:"dataset_sha256"`
	GraphRevision string                        `json:"graph_revision"`
	Scorer        string                        `json:"scorer_revision"`
	Profile       Profile                       `json:"runtime"`
	Search        conversations.RunSearchLimits `json:"search"`
	ToolCalls     int                           `json:"tool_calls"`
}

type Experiment struct {
	ID               string         `json:"id"`
	DatasetVersionID string         `json:"dataset_version_id"`
	CreatedAt        time.Time      `json:"created_at"`
	Status           string         `json:"status"`
	Counts           map[string]int `json:"counts" gorm:"-"`
	Snapshot         Snapshot       `json:"config_snapshot" gorm:"-"`
}

type experimentRow struct {
	Experiment
	ConfigSnapshot []byte
}

type caseRow struct {
	ID      string
	Payload []byte
}

func (r *Repository) Create(ctx context.Context, owner, key string, input ExperimentInput) (Experiment, error) {
	if !r.enabled {
		return Experiment{}, ErrUnavailable
	}
	parsed, err := uuid.Parse(input.DatasetVersionID)
	if err != nil || len(input.DatasetVersionID) != 36 {
		return Experiment{}, InvalidInput("dataset_version_id must be a UUID")
	}
	input.DatasetVersionID = parsed.String()
	if input.Split == "" {
		input.Split = "development"
	}
	if input.Split != "development" && input.Split != "holdout" && input.Split != "all" {
		return Experiment{}, InvalidInput("invalid experiment split")
	}
	graphs := map[string]string{"single": agentservice.EvalSingleRevision, "fixed": agentservice.EvalFixedRevision,
		"multi": agentservice.CollaborationRevision, "planned": agentservice.EvalPlannedRevision}
	graph := graphs[input.AgentMode]
	if graph == "" {
		return Experiment{}, InvalidInput("agent_mode must be single, fixed, multi or planned")
	}
	if input.WebEnabled && !r.profile.WebConfigured {
		return Experiment{}, InvalidInput("configure web lookup before enabling it for evaluation")
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return Experiment{}, err
	}
	var id string
	err = r.write(ctx, owner, "evaluation.experiment.create", key, raw, &id, func(tx *gorm.DB) (string, error) {
		dataset, err := readDataset(tx, owner, input.DatasetVersionID)
		if err != nil {
			return "", err
		}
		query := tx.Table("eval_cases").Select("id, payload").Where("dataset_version_id = ?", dataset.VersionID)
		if input.Split != "all" {
			query = query.Where("payload->>'$.split' = ?", input.Split)
		}
		var rows []caseRow
		if err := query.Order("ordinal, id").Find(&rows).Error; err != nil {
			return "", err
		}
		if len(rows) == 0 {
			return "", InvalidInput("the selected split has no cases")
		}
		snapshot := Snapshot{ExperimentInput: input, DatasetSHA256: dataset.SHA256, GraphRevision: graph,
			Scorer: ScorerRevision, Profile: r.profile, Search: conversations.RunSearchLimits{MemberLimit: 1, HitsPerMember: 5}, ToolCalls: 3}
		body, err := json.Marshal(snapshot)
		if err != nil {
			return "", err
		}
		experiment := uuid.NewString()
		if err := tx.Table("eval_experiments").Create(map[string]any{
			"id": experiment, "owner_id": owner, "dataset_version_id": dataset.VersionID,
			"config_snapshot": string(body), "config_sha256": idempotency.Digest(body),
		}).Error; err != nil {
			return "", err
		}
		for _, row := range rows {
			var item storedCase
			if err := json.Unmarshal(row.Payload, &item); err != nil {
				return "", err
			}
			if err := verifyMaterial(tx, owner, item); err != nil {
				return "", err
			}
			run, err := conversations.QueueEvaluationRun(tx, owner, item.Asset, conversations.EvaluationRunOptions{
				Profile: r.profile.ID, Graph: graph, Question: item.question(), Search: snapshot.Search,
				Visual: input.VisualEnabled, Web: input.WebEnabled, ModelCalls: r.profile.ModelCalls,
			})
			if err != nil {
				return "", err
			}
			if err := tx.Table("eval_results").Create(map[string]any{
				"id": uuid.NewString(), "experiment_id": experiment, "case_id": row.ID, "attempt_no": 1, "run_id": run, "status": "queued",
			}).Error; err != nil {
				return "", err
			}
		}
		return experiment, nil
	})
	if err != nil {
		return Experiment{}, err
	}
	return r.Get(ctx, owner, id)
}

func verifyMaterial(tx *gorm.DB, owner string, item storedCase) error {
	var row struct{ ID string }
	err := tx.Table("video_versions AS vv").Select("vv.id").
		Joins("JOIN videos v ON v.id = vv.video_id AND v.owner_id = ? AND v.deleted_at IS NULL", owner).
		Where("vv.id = ? AND v.id = ?", item.Asset.VersionID, item.Asset.VideoID).Take(&row).Error
	return notFound(err)
}

func experimentQuery(tx *gorm.DB, owner string) *gorm.DB {
	return tx.Table("eval_experiments AS e").Select("e.id, e.dataset_version_id, e.created_at, e.config_snapshot").
		Joins("JOIN users u ON u.id = e.owner_id AND u.status = 'active'").Where("e.owner_id = ?", owner)
}

func readExperiment(tx *gorm.DB, owner, id string) (Experiment, error) {
	var row experimentRow
	err := experimentQuery(tx, owner).Where("e.id = ?", id).Take(&row).Error
	if err != nil {
		return Experiment{}, notFound(err)
	}
	return populateExperiment(tx, owner, row)
}

func populateExperiment(tx *gorm.DB, owner string, row experimentRow) (Experiment, error) {
	if err := json.Unmarshal(row.ConfigSnapshot, &row.Snapshot); err != nil {
		return Experiment{}, err
	}
	var counts []struct {
		Status          string
		Count           int
		AccessibleCount int
	}
	err := tx.Table("eval_results AS er").Select("ar.status, COUNT(*) AS count, COUNT(v.id) AS accessible_count").
		Joins("JOIN runs ar ON ar.id = er.run_id AND ar.owner_id = ?", owner).
		Joins("JOIN eval_cases ec ON ec.id = er.case_id").
		Joins("LEFT JOIN video_versions vv ON vv.id = ec.video_version_id").
		Joins("LEFT JOIN videos v ON v.id = vv.video_id AND v.owner_id = ar.owner_id AND v.deleted_at IS NULL").
		Where("er.experiment_id = ?", row.ID).Group("ar.status").Find(&counts).Error
	if err != nil {
		return Experiment{}, err
	}
	result := row.Experiment
	result.Counts = map[string]int{"queued": 0, "running": 0, "succeeded": 0, "partially_succeeded": 0, "failed": 0, "timed_out": 0, "cancelled": 0}
	total := 0
	for _, item := range counts {
		if item.AccessibleCount != item.Count {
			return Experiment{}, ErrNotFound
		}
		total += item.Count
		result.Counts[item.Status] = item.Count
	}
	switch {
	case total == 0:
		return Experiment{}, ErrNotFound
	case result.Counts["queued"] == total:
		result.Status = "queued"
	case result.Counts["running"]+result.Counts["queued"] > 0:
		result.Status = "running"
	case result.Counts["cancelled"] > 0:
		result.Status = "cancelled"
	case result.Counts["succeeded"] == total:
		result.Status = "succeeded"
	default:
		result.Status = "completed_with_failures"
	}
	return result, nil
}

var readSnapshot = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}

func (r *Repository) Get(ctx context.Context, owner, id string) (Experiment, error) {
	var result Experiment
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = readExperiment(tx, owner, id)
		return err
	}, readSnapshot)
	return result, err
}

func (r *Repository) ListExperiments(ctx context.Context, owner, before string, limit int) (paging.Page[Experiment], error) {
	result := paging.Page[Experiment]{Items: make([]Experiment, 0)}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows, err := paging.Recent(experimentQuery(tx, owner), "eval_experiments", "e", owner, before, limit,
			func(row experimentRow) string { return row.ID })
		if err != nil {
			return err
		}
		result.NextCursor = rows.NextCursor
		for _, row := range rows.Items {
			item, err := populateExperiment(tx, owner, row)
			if err == ErrNotFound {
				continue
			}
			if err != nil {
				return err
			}
			result.Items = append(result.Items, item)
		}
		return nil
	}, readSnapshot)
	return result, err
}

func (r *Repository) Cancel(ctx context.Context, owner, id string) (Experiment, error) {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := readExperiment(tx, owner, id); err != nil {
			return err
		}
		var runs []string
		if err := tx.Table("eval_results").Where("experiment_id = ?", id).Order("run_id").Pluck("run_id", &runs).Error; err != nil {
			return err
		}
		for _, run := range runs {
			if err := conversations.CancelEvaluationRun(tx, owner, run); err != nil {
				return err
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Experiment{}, err
	}
	return r.Get(ctx, owner, id)
}
