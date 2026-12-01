package apiserver

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
)

func TestInternalAgentTranscriptSearchGuardsActiveExecution(t *testing.T) {
	db, files, public := ingestFixture(t)
	owner, jwt := registerAndLogin(t, public, map[string]string{"account": "agent-search-owner", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "产量：10%", 70)
	build := insertSearchableTestTranscriptBuild(t, db, owner.ID, source.version, source.cue)
	dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", source.version, build)
	created := request(public, "POST", "/api/v1/videos/"+video+"/conversations", jwt, "agent-search",
		map[string]string{"version_id": source.version})
	wantStatus(t, created, http.StatusCreated)
	id := readResponse[conversations.Conversation](t, created).ID
	repo := conversations.NewRepository(testGORM(t, db))
	run, err := repo.PrepareRun(t.Context(), owner.ID, id, "agent-search", conversations.PrepareRunInput{
		Question: "原视频说了什么？", GraphRevision: agentservice.TextFactAnswerRevision,
		SearchLimits: conversations.RunSearchLimits{MemberLimit: 1, HitsPerMember: 2},
	})
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	var expectedLimit atomic.Int32
	expectedLimit.Store(2)
	var advanceEpoch atomic.Bool
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any = map[string]any{}
		switch r.URL.Path {
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]any{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/search":
			calls.Add(1)
			var params struct {
				Limit  int
				Filter string
			}
			expected := fmt.Sprintf(`index_build_id == "%s" and owner_id == "%s" and version_id == "%s" and modality == "transcript"`,
				build, owner.ID, source.version)
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil || params.Filter != expected || params.Limit != int(expectedLimit.Load()) {
				t.Errorf("unexpected Milvus input %+v, %v", params, err)
				http.Error(w, "wrong fixture input", http.StatusBadRequest)
				return
			}
			if advanceEpoch.Swap(false) {
				if _, err := db.Exec("UPDATE runs SET execution_epoch = 8 WHERE id = ?", run.ID); err != nil {
					t.Error(err)
					http.Error(w, "could not advance fixture epoch", http.StatusInternalServerError)
					return
				}
			}
			data = []any{map[string]any{
				"vector_id": build + ":" + source.cue, "segment_id": source.cue, "owner_id": owner.ID,
				"version_id": source.version, "index_build_id": build, "modality": "transcript", "distance": 0.9,
			}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(milvus.Close)
	const serviceToken = "fixture-tools-credential"
	handler := testHandlerWithServices(t, db, io.Discard, files, nil, nil,
		config.AgentToolsConfig{Token: serviceToken, MilvusEndpoint: milvus.URL})
	path := "/internal/v1/runs/" + run.ID + "/tools/search-transcript"
	payload := map[string]any{"execution_epoch": 7, "step_key": "research:search", "query": "原字幕"}
	post := func(token string) *httptest.ResponseRecorder {
		return request(handler, "POST", path, token, "", payload)
	}
	wantStatus(t, request(public, "POST", path, serviceToken, "", payload), http.StatusNotFound)
	wantStatus(t, post(jwt), http.StatusUnauthorized)
	wantStatus(t, post("wrong-token"), http.StatusUnauthorized)
	wantStatus(t, post(serviceToken), http.StatusConflict)
	dbExec(t, db, "UPDATE runs SET execution_epoch = 7, status = 'running' WHERE id = ?", run.ID)
	payload["owner_id"] = owner.ID
	wantStatus(t, post(serviceToken), http.StatusBadRequest)
	delete(payload, "owner_id")
	payload["execution_epoch"] = 6
	stale := post(serviceToken)
	wantStatus(t, stale, http.StatusConflict)
	wantCode(t, stale, "RUN_EXECUTION_CHANGED")
	if calls.Load() != 0 {
		t.Fatal("invalid or inactive requests reached Milvus")
	}
	payload["execution_epoch"] = 7
	reply := post(serviceToken)
	wantStatus(t, reply, http.StatusOK)
	result := readResponse[conversations.ManifestTranscriptScopeResult](t, reply)
	if reply.Header().Get("Cache-Control") != "no-store" || len(result.Members) != 1 ||
		result.Members[0].VideoID != video || result.Members[0].Status != "searched" || result.Members[0].Result == nil ||
		len(result.Members[0].Result.Hits) != 1 || result.Members[0].Result.Hits[0].Content != source.text {
		t.Fatalf("unexpected transcript coverage: %+v", result)
	}
	otherCue := uuid.NewString()
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 1, 750, 1250, '范围内但不在冻结构建的字幕')`, otherCue, source.version)
	start, end := int64(750), int64(1250)
	for _, candidate := range []struct {
		id, text string
		late     bool
	}{
		{source.cue, "不匹配的字幕", false}, {otherCue, "范围内但不在冻结构建的字幕", false},
		{source.cue, source.text, true},
	} {
		forged := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if candidate.late {
				if _, err := db.Exec("UPDATE runs SET execution_epoch = 8 WHERE id = ?", run.ID); err != nil {
					t.Error(err)
					http.Error(w, "could not advance fixture epoch", http.StatusInternalServerError)
					return
				}
			}
			_ = json.NewEncoder(w).Encode(agentservice.TextFactResult{
				RunID: run.ID, ExecutionEpoch: 7, GraphRevision: agentservice.TextFactAnswerRevision, Status: "evidence_found",
				Coverage: agentservice.TextFactCoverage{ConversationID: id, Members: []agentservice.TextFactMember{
					{VideoID: video, VideoTitle: "fixture", VersionID: &source.version, Position: 1, Status: "searched", HitCount: 1},
				}},
				Evidence: []agentservice.TranscriptCitation{{
					Kind: "transcript", VideoID: video, VideoTitle: "fixture", VersionID: source.version, EvidenceID: candidate.id,
					StartMS: &start, EndMS: &end, Text: candidate.text,
					EvidenceURL: "/api/v1/runs/" + run.ID + "/videos/" + video + "/evidence/transcript/" + candidate.id,
				}},
				Answer: &agentservice.TextFactAnswer{Kind: "extractive", Message: "原字幕", Excerpts: []agentservice.AnswerExcerpt{
					{SourceType: "source_grounded", EvidenceID: candidate.id, Text: candidate.text},
				}},
			})
		}))
		client, err := agentservice.NewClient(forged.URL, serviceToken)
		if err != nil {
			forged.Close()
			t.Fatal(err)
		}
		got, err := repo.ExecuteAgentTextFact(t.Context(), owner.ID, run.ID, 7, client)
		forged.Close()
		want := agentservice.ErrInvalidRunResult
		if candidate.late {
			want = conversations.ErrRunExecutionChanged
			dbExec(t, db, "UPDATE runs SET execution_epoch = 7 WHERE id = ?", run.ID)
		}
		if !errors.Is(err, want) || got.RunID != "" {
			t.Fatalf("unverified reply passed: %+v, %v", got, err)
		}
	}
	if python := os.Getenv("AGENT_TEST_PYTHON"); python != "" {
		remote := httptest.NewServer(handler)
		defer remote.Close()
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
		command.Env = append(os.Environ(), "INTERNAL_SERVICE_TOKEN="+serviceToken, "GO_TOOLS_BASE_URL="+remote.URL)
		command.Stderr = os.Stderr
		output, err := command.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = command.Process.Kill()
			_ = command.Wait()
		}()
		scanner := bufio.NewScanner(output)
		if !scanner.Scan() {
			t.Fatalf("Python Agent did not start: %v", scanner.Err())
		}
		client, err := agentservice.NewClient("http://127.0.0.1:"+scanner.Text(), serviceToken)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := repo.ExecuteAgentTextFact(t.Context(), owner.ID, run.ID, 7, client)
		if err != nil || answer.Answer == nil || len(answer.Answer.Excerpts) != 1 || answer.Answer.Excerpts[0].Text != source.text ||
			len(answer.Evidence) != 1 || answer.Evidence[0].EvidenceID != source.cue {
			t.Fatalf("unexpected verified Agent result: %+v, %v", answer, err)
		}
		t.Log("Go executed the real Python Agent and verified the reply against the frozen transcript index.")
		analysis := uuid.NewString()
		dbExec(t, db, `INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, status)
			VALUES (?, ?, ?, 'frame_analysis', REPEAT('8', 64), 'succeeded')`, analysis, owner.ID, source.version)
		dbExec(t, db, `INSERT INTO video_frame_analyses (task_id, frame_id, kind, input_key, result)
			VALUES (?, ?, 'ocr', REPEAT('8', 64),
			JSON_OBJECT('model', 'fixture-ocr', 'prompt_revision', 1, 'text', '产量：20%', 'uncertain', CAST('false' AS JSON)))`, analysis, source.frame)
		second := request(handler, "POST", "/api/v1/videos/"+video+"/conversations", jwt, "collaboration",
			map[string]string{"version_id": source.version})
		wantStatus(t, second, http.StatusCreated)
		secondID := readResponse[conversations.Conversation](t, second).ID
		messages := "/api/v1/conversations/" + secondID + "/messages"
		question := map[string]any{"content": "比较 0:01 的画面与字幕", "playback_ms": 1000}
		queued := request(handler, "POST", messages, jwt, "collaboration-run", question)
		wantStatus(t, queued, http.StatusAccepted)
		accepted := readResponse[struct {
			RunID     string `json:"run_id"`
			EventsURL string `json:"events_url"`
		}](t, queued)
		wantStatus(t, request(handler, "POST", messages, jwt, "another-run", question), http.StatusConflict)
		dbExec(t, db, `UPDATE runs SET status = 'running', execution_epoch = 1,
			lease_expires_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?`, accepted.RunID)
		expectedLimit.Store(4)
		worked, err := repo.RunNextAgent(t.Context(), client)
		expectedLimit.Store(2)
		if err != nil || !worked {
			t.Fatalf("durable Agent work failed: %v, %v", worked, err)
		}
		saved := request(handler, "GET", "/api/v1/runs/"+accepted.RunID, jwt, "", nil)
		wantStatus(t, saved, http.StatusOK)
		view := readResponse[conversations.AgentRunView](t, saved)
		if view.Status != "partially_succeeded" || view.Result == nil || view.Result.ExecutionEpoch != 2 ||
			view.Result.Collaboration == nil || len(view.Result.Collaboration.Conflicts) != 1 ||
			len(view.Result.Collaboration.Frames) != 1 || len(view.Evidence) != 2 {
			t.Fatalf("unexpected published collaborative result: %+v, %s", view, saved.Body.String())
		}
		wantStatus(t, request(handler, "GET", view.Result.Collaboration.Frames[0].EvidenceURL, jwt, "", nil), http.StatusOK)
		events := request(handler, "GET", accepted.EventsURL, jwt, "", nil)
		wantStatus(t, events, http.StatusOK)
		if !strings.Contains(events.Body.String(), "event: run.partially_completed") {
			t.Fatalf("missing terminal event: %s", events.Body.String())
		}
		page := request(handler, "GET", messages, jwt, "", nil)
		wantStatus(t, page, http.StatusOK)
		if entries := readResponse[struct{ Items []conversations.ChatMessage }](t, page).Items; len(entries) != 2 ||
			entries[0].Role != "user" || entries[1].Role != "assistant" || !strings.Contains(entries[1].Content, "20%") {
			t.Fatalf("unexpected published messages: %+v", entries)
		}
		wantStatus(t, request(handler, "POST", messages, jwt, "collaboration-run", question), http.StatusAccepted)
		assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM runs WHERE conversation_id = ?", secondID)
		dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
		wantStatus(t, request(handler, "GET", "/api/v1/runs/"+accepted.RunID, jwt, "", nil), http.StatusNotFound)
		dbExec(t, db, "UPDATE videos SET deleted_at = NULL WHERE id = ?", video)
		t.Log("Public chat submission, lease reclaim, four roles, conflict follow-up and Go publication completed end to end.")
	}
	advanceEpoch.Store(true)
	late := post(serviceToken)
	wantStatus(t, late, http.StatusConflict)
	wantCode(t, late, "RUN_EXECUTION_CHANGED")
	before := calls.Load()
	payload["execution_epoch"] = 8
	dbExec(t, db, "UPDATE runs SET cancel_requested = TRUE WHERE id = ?", run.ID)
	wantStatus(t, post(serviceToken), http.StatusConflict)
	if calls.Load() != before {
		t.Fatal("a cancelled run reached Milvus")
	}
}
