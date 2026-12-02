package apiserver

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/auth"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/evaluation"
	"videoassistant/backend/internal/tasks"
)

func TestEvaluationRunsThreeRealGraphsOnFrozenEvidence(t *testing.T) {
	python := os.Getenv("AGENT_TEST_PYTHON")
	if python == "" {
		t.Skip("AGENT_TEST_PYTHON enables the integration test with the actual Python graphs")
	}
	db, files, public := ingestFixture(t)
	owner, jwt := registerAndLogin(t, public, map[string]string{"account": "eval-owner", "password": "fixture password"})
	_, outsider := registerAndLogin(t, public, map[string]string{"account": "eval-outsider", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "产量：10%", 70)
	build := insertSearchableTestTranscriptBuild(t, db, owner.ID, source.version, source.cue)
	dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", source.version, build)
	analysis := uuid.NewString()
	dbExec(t, db, "INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, status) VALUES (?, ?, ?, 'frame_analysis', REPEAT('8', 64), 'succeeded')", analysis, owner.ID, source.version)
	dbExec(t, db, `INSERT INTO video_frame_analyses (task_id, frame_id, kind, input_key, result)
		VALUES (?, ?, 'ocr', REPEAT('8', 64),
		JSON_OBJECT('model', 'fixture-ocr', 'prompt_revision', 1, 'text', '产量：20%', 'uncertain', CAST('false' AS JSON)))`, analysis, source.frame)
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var data any = map[string]any{}
		switch req.URL.Path {
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]any{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/search":
			var input struct {
				Limit  int
				Filter string
			}
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.Limit != 5 || !strings.Contains(input.Filter, build) {
				t.Errorf("experiment did not use its frozen build and budget: %+v, %v", input, err)
				http.Error(w, "invalid lookup", 400)
				return
			}
			data = []any{map[string]any{"vector_id": build + ":" + source.cue, "segment_id": source.cue,
				"owner_id": owner.ID, "version_id": source.version, "index_build_id": build, "modality": "transcript", "distance": .9}}
		default:
			http.NotFound(w, req)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer milvus.Close()
	dbx := testGORM(t, db)
	toolConfig := config.AgentToolsConfig{Token: "evaluation-services-fixture", MilvusEndpoint: milvus.URL}
	profile := evaluation.NewProfile(toolConfig, nil, config.ModelQuotaConfig{RunCalls: 12})
	eval := evaluation.New(dbx, profile, true)
	agent := conversations.NewRepository(dbx).WithAgentExecution(conversations.AgentExecution{EvaluationProfile: profile.ID})
	authService, err := auth.NewService(auth.NewRepository(dbx), []byte("fixture-signing-key-for-collection-tests"))
	if err != nil {
		t.Fatal(err)
	}
	handler := New(authService, nil, nil, agent, nil, tasks.NewRepository(dbx), db.PingContext, slog.New(slog.NewTextHandler(io.Discard, nil)), toolConfig, eval)
	base := "/api/v1/eval"
	input := evaluation.DatasetInput{Name: "控制变量回归", Assets: map[string]string{"chart": video}, Cases: []evaluation.Case{{
		Key: "output-conflict", Category: "visual", Split: "development", Provenance: "synthetic_fixture",
		Input: evaluation.CaseInput{AssetRef: "chart", Instruction: "比较 0:01 的画面与字幕"},
		Expected: evaluation.Expected{Keywords: []string{"10%", "20%"}, ReferenceRanges: []evaluation.Range{{StartMS: 750, EndMS: 1250}},
			Rubric: "逐条核对字幕和画面，保留原有差异"},
	}}}
	splitViolation := input
	holdout := input.Cases[0]
	holdout.Key, holdout.Split = "cross-split", "holdout"
	splitViolation.Cases = append([]evaluation.Case{input.Cases[0]}, holdout)
	wantStatus(t, request(handler, "POST", base+"/datasets/import", jwt, "split-leak", splitViolation), 400)
	imported := request(handler, "POST", base+"/datasets/import", jwt, "fixture-dataset", input)
	wantStatus(t, imported, 201)
	dataset := readResponse[evaluation.DatasetVersion](t, imported)
	wantStatus(t, request(handler, "POST", base+"/datasets/import", outsider, "other-import", input), 404)
	replay := request(handler, "POST", base+"/datasets/import", jwt, "fixture-dataset", input)
	wantStatus(t, replay, 201)
	if readResponse[evaluation.DatasetVersion](t, replay).VersionID != dataset.VersionID {
		t.Fatal("dataset import duplicated on replay")
	}
	secondBuild := insertSearchableTestTranscriptBuild(t, db, owner.ID, source.version, source.cue)
	dbExec(t, db, "UPDATE index_publications SET build_id = ?, revision = revision + 1 WHERE version_id = ? AND modality = 'transcript'", secondBuild, source.version)
	later := uuid.NewString()
	dbExec(t, db, "INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, status) VALUES (?, ?, ?, 'frame_analysis', REPEAT('9', 64), 'succeeded')", later, owner.ID, source.version)
	dbExec(t, db, `INSERT INTO video_frame_analyses (task_id, frame_id, kind, input_key, result)
		VALUES (?, ?, 'ocr', REPEAT('9', 64),
		JSON_OBJECT('model', 'fixture-ocr', 'prompt_revision', 1, 'text', '新增观察', 'uncertain', CAST('false' AS JSON)))`, later, source.frame)

	client := launchEvaluationAgent(t, python, handler, toolConfig.Token)
	var ids []string
	for _, route := range []string{"single", "fixed", "multi"} {
		options := evaluation.ExperimentInput{
			DatasetVersionID: dataset.VersionID, AgentMode: route, VisualEnabled: true,
		}
		created := request(handler, "POST", base+"/experiments", jwt, "route-"+route, options)
		if created.Code != 202 {
			_, detail := eval.Create(t.Context(), owner.ID, "route-"+route, options)
			t.Logf("preparing %s returned %v", route, detail)
		}
		wantStatus(t, created, 202)
		experiment := readResponse[evaluation.Experiment](t, created)
		if experiment.Counts["queued"] != 1 {
			t.Fatalf("missing queued case: %+v", experiment)
		}
		ids = append(ids, experiment.ID)
	}
	if worked, err := agent.RunNextAgent(t.Context(), client); err != nil || worked {
		t.Fatalf("interactive pool consumed evaluation work: %v %v", worked, err)
	}
	for range ids {
		if worked, err := agent.RunNextEvaluation(t.Context(), client); err != nil || !worked {
			t.Fatalf("evaluation worker did not finish: %v %v", worked, err)
		}
	}
	comparePath := base + "/compare?experiment_ids=" + strings.Join(ids, ",")
	compared := request(handler, "GET", comparePath, jwt, "", nil)
	wantStatus(t, compared, 200)
	comparison := readResponse[evaluation.Comparison](t, compared)
	if !comparison.Controlled || len(comparison.Reports) != 3 || strings.Join(comparison.Differences, ",") != "agent_mode" {
		t.Fatalf("not a fair route comparison: %+v", comparison)
	}
	for i, report := range comparison.Reports {
		if len(report.Results) != 1 || report.Metrics.Total != 1 || report.Metrics.Reviewed != 0 {
			t.Fatalf("wrong case denominator: %+v", report)
		}
		item := report.Results[0]
		expectedCalls := []int{3, 2, 3}[i]
		if item.Output == nil || item.QueueMS == nil || item.ExecutionMS == nil || item.ToolCalls != expectedCalls || len(item.Attempts) != 1 ||
			item.Material.TranscriptIndex == nil || item.Material.TranscriptIndex.BuildID != build ||
			item.Diagnostics == nil || item.Diagnostics.ReferenceCoverage == nil || *item.Diagnostics.ReferenceCoverage != 1 ||
			item.Output.Collaboration == nil || len(item.Output.Collaboration.Frames) != 1 ||
			item.Output.Collaboration.Frames[0].AnalysisID != analysis {
			t.Fatalf("missing verified evidence, timings or tool usage for %d: %+v · %s", i, item, compared.Body.String())
		}
	}
	report := comparison.Reports[0]
	no, yes := false, true
	review := base + "/experiments/" + report.ID + "/results/" + report.Results[0].ID + "/review"
	wantStatus(t, request(handler, "PUT", review, outsider, "", evaluation.HumanScore{Correct: &no, Supported: &yes}), 404)
	wantStatus(t, request(handler, "PUT", review, jwt, "", evaluation.HumanScore{Correct: &no, Supported: &yes, Notes: "=fixture"}), 204)
	path := base + "/experiments/" + report.ID
	exported := request(handler, "GET", path+"/export", jwt, "", nil)
	wantStatus(t, exported, 200)
	records, err := csv.NewReader(strings.NewReader(exported.Body.String())).ReadAll()
	if err != nil || len(records) != 2 || !strings.Contains(exported.Body.String(), "'=fixture") ||
		!strings.Contains(exported.Header().Get("Content-Disposition"), report.ID) {
		t.Fatalf("invalid result export %v, %s", err, exported.Body.String())
	}
	withReview := readResponse[evaluation.Report](t, request(handler, "GET", path, jwt, "", nil))
	if withReview.Metrics.Reviewed != 1 || withReview.Metrics.Correct != 0 || withReview.Metrics.Supported != 1 {
		t.Fatalf("human scores were not kept separate: %+v", withReview.Metrics)
	}
	wantStatus(t, request(handler, "GET", path, outsider, "", nil), 404)
	wantStatus(t, request(handler, "GET", base+"/datasets?limit=1", jwt, "", nil), 200)
	wantStatus(t, request(handler, "GET", base+"/experiments?limit=1", jwt, "", nil), 200)

	cancelled := request(handler, "POST", base+"/experiments", jwt, "cancelled", evaluation.ExperimentInput{DatasetVersionID: dataset.VersionID, AgentMode: "multi"})
	wantStatus(t, cancelled, 202)
	cancelPath := base + "/experiments/" + readResponse[evaluation.Experiment](t, cancelled).ID
	wantStatus(t, request(handler, "POST", cancelPath+"/cancel", jwt, "", nil), 202)
	closed := readResponse[evaluation.Report](t, request(handler, "GET", cancelPath, jwt, "", nil))
	if closed.Counts["cancelled"] != 1 || closed.Metrics.Total != 1 || len(closed.Results[0].Attempts) != 0 {
		t.Fatalf("cancelled case disappeared from its denominator: %+v", closed)
	}
	drift := request(handler, "POST", base+"/experiments", jwt, "runtime-drift", evaluation.ExperimentInput{DatasetVersionID: dataset.VersionID, AgentMode: "fixed"})
	wantStatus(t, drift, 202)
	mismatched := conversations.NewRepository(dbx).WithAgentExecution(conversations.AgentExecution{EvaluationProfile: "changed-runtime"})
	if worked, err := mismatched.RunNextEvaluation(t.Context(), client); err != nil || !worked {
		t.Fatalf("failed evaluation could not be recorded %t %v", worked, err)
	}
	driftPath := base + "/experiments/" + readResponse[evaluation.Experiment](t, drift).ID
	failed := readResponse[evaluation.Report](t, request(handler, "GET", driftPath, jwt, "", nil))
	if failed.Counts["failed"] != 1 || failed.Metrics.Total != 1 || len(failed.Results[0].Attempts) != 1 ||
		failed.Results[0].ErrorCode == nil || *failed.Results[0].ErrorCode != "EVALUATION_RUNTIME_CHANGED" || failed.Results[0].ToolCalls != 0 {
		t.Fatalf("runtime drift was not preserved as a failed attempt: %+v", failed)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
	wantStatus(t, request(handler, "GET", path, jwt, "", nil), 404)
	wantStatus(t, request(handler, "GET", path+"/export", jwt, "", nil), 404)
	wantStatus(t, request(handler, "GET", comparePath, jwt, "", nil), 404)
}

func launchEvaluationAgent(t *testing.T, python string, handler http.Handler, token string) *agentservice.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	script := `
import socket
import uvicorn
from app.main import create_app
server = uvicorn.Server(uvicorn.Config(create_app(), log_level="warning", access_log=False))
with socket.socket() as listener:
    listener.bind(("127.0.0.1", 0))
    listener.listen()
    print(listener.getsockname()[1], flush=True)
    server.run(sockets=[listener])
`
	command := exec.CommandContext(t.Context(), python, "-c", script)
	command.Dir = filepath.Join("..", "..", "..", "agent-service")
	command.Env = append(os.Environ(), "INTERNAL_SERVICE_TOKEN="+token, "GO_TOOLS_BASE_URL="+server.URL)
	command.Stderr = os.Stderr
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	port := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(output)
		if scanner.Scan() {
			port <- scanner.Text()
			return
		}
		port <- ""
	}()
	select {
	case assigned := <-port:
		client, err := agentservice.NewClient("http://127.0.0.1:"+assigned, token)
		if err != nil || assigned == "" {
			t.Fatalf("Python Agent did not start: %v", err)
		}
		return client
	case <-time.After(12 * time.Second):
		t.Fatal("Python Agent did not publish a port")
		return nil
	}
}
