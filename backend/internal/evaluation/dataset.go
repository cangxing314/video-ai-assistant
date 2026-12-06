package evaluation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/paging"
)

type InvalidInput string

func (e InvalidInput) Error() string { return string(e) }

var ErrNotFound = conversations.ErrNotFound
var ErrUnavailable = errors.New("evaluation requires a configured Agent service")
var ErrIncomparable = errors.New("experiments must use the same dataset version, split and scorer")

type Repository struct {
	db      *gorm.DB
	profile Profile
	enabled bool
}

func New(db *gorm.DB, profile Profile, enabled bool) *Repository {
	return &Repository{db: db, profile: profile, enabled: enabled}
}

type Range struct {
	StartMS int64 `json:"start_ms"`
	EndMS   int64 `json:"end_ms"`
}

type Expected struct {
	Keywords                []string `json:"keywords,omitempty"`
	MustAbstain             bool     `json:"must_abstain,omitempty"`
	MustExplainMissingVideo bool     `json:"must_explain_missing_video,omitempty"`
	ReferenceRanges         []Range  `json:"reference_ranges,omitempty"`
	Rubric                  string   `json:"rubric"`
}

type Turn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type CaseInput struct {
	AssetRef     string `json:"asset_ref"`
	Instruction  string `json:"instruction"`
	Conversation []Turn `json:"conversation,omitempty"`
}

type Case struct {
	Key        string    `json:"case_id"`
	Category   string    `json:"category"`
	Split      string    `json:"split"`
	Input      CaseInput `json:"input"`
	Expected   Expected  `json:"expected"`
	Provenance string    `json:"provenance"`
}

type DatasetInput struct {
	Name   string            `json:"name"`
	Assets map[string]string `json:"assets,omitempty"`
	Cases  []Case            `json:"cases"`
}

type DatasetVersion struct {
	DatasetID string    `json:"dataset_id"`
	VersionID string    `json:"version_id"`
	Name      string    `json:"name"`
	Revision  int       `json:"revision"`
	CaseCount int       `json:"case_count"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

type storedCase struct {
	Case
	Asset conversations.RetrievalMember `json:"material"`
}

func (c Case) question() string {
	if len(c.Input.Conversation) == 0 {
		return c.Input.Instruction
	}
	var combined strings.Builder
	for _, turn := range c.Input.Conversation {
		fmt.Fprintf(&combined, "%s: %s\n", turn.Role, turn.Content)
	}
	fmt.Fprintf(&combined, "user: %s", c.Input.Instruction)
	return combined.String()
}

func validText(value string, limit int) bool {
	return utf8.ValidString(value) && strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= limit
}

func checkCase(c Case) error {
	if !validText(c.Key, 191) || !validText(c.Input.AssetRef, 191) || !validText(c.question(), 8000) ||
		!validText(c.Input.Instruction, 8000) || !validText(c.Expected.Rubric, 4000) ||
		len(c.Input.Conversation) > 10 || len(c.Expected.Keywords) > 30 || len(c.Expected.ReferenceRanges) > 30 {
		return InvalidInput("invalid case text, rubric or evidence limits")
	}
	switch c.Category {
	case "qa", "visual", "insufficient_evidence", "summary", "chapters", "note":
	default:
		return InvalidInput("unknown case category")
	}
	if c.Split != "development" && c.Split != "holdout" {
		return InvalidInput("case split must be development or holdout")
	}
	switch c.Provenance {
	case "synthetic_fixture", "human_verified", "transcript_derived":
	default:
		return InvalidInput("case provenance must be synthetic_fixture, human_verified or transcript_derived")
	}
	for _, turn := range c.Input.Conversation {
		if (turn.Role != "user" && turn.Role != "assistant") || !validText(turn.Content, 4000) {
			return InvalidInput("invalid conversation turn")
		}
	}
	for _, interval := range c.Expected.ReferenceRanges {
		if interval.StartMS < 0 || interval.EndMS <= interval.StartMS {
			return InvalidInput("expected evidence ranges must have increasing nonnegative times")
		}
	}
	for _, keyword := range c.Expected.Keywords {
		if !validText(keyword, 191) {
			return InvalidInput("invalid expected keyword")
		}
	}
	return nil
}

func (r *Repository) Import(ctx context.Context, owner, key string, input DatasetInput) (DatasetVersion, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !validText(input.Name, 191) || len(input.Cases) == 0 || len(input.Cases) > 1000 {
		return DatasetVersion{}, InvalidInput("provide a dataset name and 1 to 1000 cases")
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return DatasetVersion{}, err
	}
	var version string
	err = r.write(ctx, owner, "evaluation.dataset.import", key, raw, &version, func(tx *gorm.DB) (string, error) {
		rows := make([]storedCase, 0, len(input.Cases))
		keys := make(map[string]bool)
		splits := make(map[string]string)
		assets := make(map[string]conversations.RetrievalMember)
		for _, item := range input.Cases {
			if err := checkCase(item); err != nil {
				return "", InvalidInput(item.Key + ": " + err.Error())
			}
			normalizedKey := strings.ToLower(item.Key)
			if keys[normalizedKey] {
				return "", InvalidInput("duplicate case_id: " + item.Key)
			}
			keys[normalizedKey] = true
			video := input.Assets[item.Input.AssetRef]
			if video == "" {
				video = item.Input.AssetRef
			}
			parsed, err := uuid.Parse(video)
			if err != nil || len(video) != 36 {
				return "", InvalidInput("map asset_ref to an accessible video ID: " + item.Input.AssetRef)
			}
			video = parsed.String()
			if previous := splits[video]; previous != "" && previous != item.Split {
				return "", InvalidInput("one video cannot appear in both dataset splits")
			}
			splits[video] = item.Split
			asset, exists := assets[video]
			if !exists {
				asset, err = conversations.FreezeEvaluationAsset(tx, owner, video)
				if err != nil {
					return "", err
				}
				assets[video] = asset
			}
			rows = append(rows, storedCase{Case: item, Asset: asset})
		}
		content, err := json.Marshal(rows)
		if err != nil {
			return "", err
		}
		dataset, version := uuid.NewString(), uuid.NewString()
		if err := tx.Table("eval_datasets").Create(map[string]any{"id": dataset, "owner_id": owner, "name": input.Name}).Error; err != nil {
			return "", err
		}
		if err := tx.Table("eval_dataset_versions").Create(map[string]any{
			"id": version, "dataset_id": dataset, "revision": 1, "sha256": idempotency.Digest(content), "case_count": len(rows),
		}).Error; err != nil {
			return "", err
		}
		for i, row := range rows {
			body, err := json.Marshal(row)
			if err != nil {
				return "", err
			}
			if err := tx.Table("eval_cases").Create(map[string]any{
				"id": uuid.NewString(), "dataset_version_id": version, "case_key": row.Key, "category": row.Category,
				"ordinal": i + 1, "video_version_id": row.Asset.VersionID, "payload": string(body),
			}).Error; err != nil {
				return "", err
			}
		}
		return version, nil
	})
	if err != nil {
		return DatasetVersion{}, err
	}
	return readDataset(r.db.WithContext(ctx), owner, version)
}

func (r *Repository) write(ctx context.Context, owner, scope, key string, request []byte, id *string, write func(*gorm.DB) (string, error)) error {
	if err := idempotency.Validate(key); err != nil {
		return err
	}
	digest := idempotency.Digest(request)
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return err
		}
		now := time.Now().UTC()
		saved, err := idempotency.Lookup(tx, owner, scope, key, digest, now)
		if err != nil || saved != "" {
			*id = saved
			return err
		}
		*id, err = write(tx)
		if err != nil {
			return err
		}
		return idempotency.Remember(tx, owner, scope, key, digest, *id, now)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
}

func datasets(tx *gorm.DB, owner string) *gorm.DB {
	return tx.Table("eval_datasets AS d").
		Select("d.id AS dataset_id, dv.id AS version_id, d.name, dv.revision, dv.case_count, dv.sha256, d.created_at").
		Joins("JOIN eval_dataset_versions dv ON dv.dataset_id = d.id").Where("d.owner_id = ?", owner)
}

func readDataset(tx *gorm.DB, owner, version string) (DatasetVersion, error) {
	var row DatasetVersion
	err := datasets(tx, owner).Where("dv.id = ?", version).Take(&row).Error
	return row, notFound(err)
}

func (r *Repository) ListDatasets(ctx context.Context, owner, before string, limit int) (paging.Page[DatasetVersion], error) {
	return paging.Recent(datasets(r.db.WithContext(ctx), owner), "eval_datasets", "d", owner, before, limit,
		func(row DatasetVersion) string { return row.DatasetID })
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}
