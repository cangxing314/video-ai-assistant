package apiserver

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"videoassistant/backend/internal/tasks"
)

func writeEngineeringEvidence(t *testing.T, filename string, result any) {
	t.Helper()
	dir := os.Getenv("ENGINEERING_REPORT_DIR")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filename), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

type timingSummary struct {
	Samples int     `json:"samples"`
	P50MS   float64 `json:"p50_ms"`
	P95MS   float64 `json:"p95_ms"`
}

func summarizeTimings(samples []float64) timingSummary {
	if len(samples) == 0 {
		return timingSummary{}
	}
	samples = slices.Clone(samples)
	slices.Sort(samples)
	rank := func(p float64) float64 {
		return math.Round(samples[int(math.Ceil(p*float64(len(samples))))-1]*1000) / 1000
	}
	return timingSummary{Samples: len(samples), P50MS: rank(.50), P95MS: rank(.95)}
}

func TestDeletedVideoRejectsLateSourcePublication(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "deleted-source", "password": "fixture password"})
	video, requestID := confirmQueuedSubtitle(t, handler, token, subrip, srtA)
	delivery := loadDelivery(t, db, video.TaskIDs[0])
	repo := tasks.NewRepository(testGORM(t, db))
	attempt := claim(t, repo, delivery)
	if attempt.RequestID == nil || *attempt.RequestID != requestID {
		t.Fatalf("attempt lost request identity: %+v", attempt.RequestID)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video.ID)
	wantStatus(t, request(handler, "GET", "/api/v1/videos/"+video.ID, token, "", nil), 404)
	wantStatus(t, request(handler, "GET", "/api/v1/tasks/"+delivery.TaskID, token, "", nil), 404)
	if err := repo.Finish(t.Context(), *attempt, tasks.Outcome{
		SubtitleCues: []tasks.SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "late result"}},
	}); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM task_attempts WHERE task_id = ? AND status = 'cancelled'", delivery.TaskID)
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM artifacts WHERE version_id = ? AND kind = 'source_verified'", attempt.VersionID)
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments WHERE version_id = ?", attempt.VersionID)
	if replay, err := repo.Claim(t.Context(), delivery, time.Minute); err != nil || replay != nil {
		t.Fatalf("old delivery reclaimed a deleted source: %+v, %v", replay, err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM processing_tasks WHERE id = ? AND owner_id = ? AND status = 'cancelled'", delivery.TaskID, owner.ID)
}

func TestEngineeringTaskHistoryQuery(t *testing.T) {
	if os.Getenv("ENGINEERING_REPORT_DIR") == "" {
		t.Skip("ENGINEERING_REPORT_DIR enables query measurements")
	}
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "history-measure", "password": "fixture password"})
	other, otherToken := registerAndLogin(t, handler, map[string]string{"account": "history-other", "password": "fixture password"})
	_, delivery := queuedSource(t, db, handler, token, srtA)
	_, otherDelivery := queuedSource(t, db, handler, otherToken, srtA)
	dbx := testGORM(t, db)
	repo := tasks.NewRepository(dbx)
	version := claim(t, repo, delivery).VersionID
	otherVersion := claim(t, repo, otherDelivery).VersionID
	const taskCount, otherCount, cadence, limit = 6000, 12000, 150, 20
	tasksToInsert := make([]map[string]any, taskCount+otherCount)
	for i := range tasksToInsert {
		status := "succeeded"
		taskOwner, taskVersion := owner.ID, version
		if i%cadence == 0 {
			status = "failed"
		}
		if i >= taskCount {
			taskOwner, taskVersion = other.ID, otherVersion
			if i%3 == 0 {
				status = "failed"
			}
		}
		tasksToInsert[i] = map[string]any{
			"id": uuid.NewString(), "owner_id": taskOwner, "version_id": taskVersion, "status": status,
			"stage": tasks.StageSummary, "config_sha256": strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", ""),
			"created_at": time.Unix(int64(i), 0).UTC().AddDate(40, 0, 0),
		}
	}
	if err := dbx.Table("processing_tasks").CreateInBatches(tasksToInsert, 200).Error; err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "ANALYZE TABLE processing_tasks")
	var query string
	var args []any
	var queries int
	if err := dbx.Callback().Query().After("gorm:query").Register("measure_task_history", func(tx *gorm.DB) {
		query, args = tx.Statement.SQL.String(), slices.Clone(tx.Statement.Vars)
		queries++
	}); err != nil {
		t.Fatal(err)
	}
	page, err := repo.List(t.Context(), owner.ID, tasks.HistoryFilter{Status: "failed", Limit: limit})
	if err != nil || len(page.Items) != limit || page.NextCursor == nil || queries != 1 {
		t.Fatalf("expected one database round trip and a complete page, queries=%d err=%v", queries, err)
	}
	if !strings.Contains(query, "processing_tasks AS t") {
		t.Fatalf("unexpected task history SQL: %s", query)
	}
	index := "idx_tasks_owner_status_recent"
	baseline := strings.Replace(query, "processing_tasks AS t", "processing_tasks AS t IGNORE INDEX ("+index+")", 1)
	type measurement struct {
		Plan    string        `json:"explain_analyze"`
		Latency timingSummary `json:"latency"`
		Rows    int           `json:"rows_returned"`
	}
	measure := func(sql string) (measurement, []string) {
		t.Helper()
		var result measurement
		if err := db.QueryRowContext(t.Context(), "EXPLAIN ANALYZE "+sql, args...).Scan(&result.Plan); err != nil {
			t.Fatal(err)
		}
		var samples []float64
		var ids []string
		for i := range 31 {
			start := time.Now()
			var rows []tasks.HistoryTask
			if err := dbx.Raw(sql, args...).Scan(&rows).Error; err != nil {
				t.Fatal(err)
			}
			if i > 0 {
				samples = append(samples, float64(time.Since(start).Microseconds())/1000)
			} else {
				for _, row := range rows {
					ids = append(ids, row.ID)
				}
			}
		}
		result.Latency = summarizeTimings(samples)
		result.Rows = len(ids)
		return result, ids
	}
	before, oldIDs := measure(baseline)
	after, newIDs := measure(query)
	if !slices.Equal(oldIDs, newIDs) || len(newIDs) != limit+1 || !strings.Contains(after.Plan, index) {
		t.Fatalf("index changed results or was unused: %s", after.Plan)
	}
	writeEngineeringEvidence(t, "task-history-query.json", map[string]any{
		"owner_tasks": taskCount + 1, "other_owner_tasks": otherCount + 1,
		"matching_tasks": taskCount / cadence, "queries_per_page": queries,
		"page_limit": limit, "sql": query, "without_status_index": before, "with_status_index": after,
	})
}
