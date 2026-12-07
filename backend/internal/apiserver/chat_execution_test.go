package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/weblookup"
)

const chatFixtureToken = "step-twelve-service-fixture"

type chatExecutionFixture struct {
	db                                         *sql.DB
	handler                                    http.Handler
	token, owner, video, version, conversation string
}

func newChatExecutionFixture(t *testing.T) chatExecutionFixture {
	t.Helper()
	db, files, public := ingestFixture(t)
	owner, token := registerAndLogin(t, public, map[string]string{"account": "chat-controls-owner", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "原字幕仍可查阅。", 30)
	opened := request(public, "POST", "/api/v1/videos/"+video+"/conversations", token, "chat-controls",
		map[string]string{"version_id": source.version})
	wantStatus(t, opened, http.StatusCreated)
	return chatExecutionFixture{db: db, handler: testHandlerWithServices(t, db, io.Discard, files, nil, nil,
		config.AgentToolsConfig{Token: chatFixtureToken}), token: token, owner: owner.ID,
		video: video, version: source.version, conversation: readResponse[conversations.Conversation](t, opened).ID}
}

func (f chatExecutionFixture) ask(t *testing.T, key string, web *bool) string {
	t.Helper()
	payload := map[string]any{"content": "查找光伏原理的网页"}
	if web != nil {
		payload["web_enabled"] = *web
	}
	reply := request(f.handler, "POST", "/api/v1/conversations/"+f.conversation+"/messages", f.token, key, payload)
	wantStatus(t, reply, http.StatusAccepted)
	return readResponse[conversations.PreparedRun](t, reply).ID
}

func (f chatExecutionFixture) view(t *testing.T, run string) conversations.AgentRunView {
	t.Helper()
	reply := request(f.handler, "GET", "/api/v1/runs/"+run, f.token, "", nil)
	wantStatus(t, reply, http.StatusOK)
	return readResponse[conversations.AgentRunView](t, reply)
}

func (f chatExecutionFixture) fakeAgent(t *testing.T, calls *atomic.Int32) *agentservice.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var handoff agentservice.RunRequest
		if err := json.NewDecoder(r.Body).Decode(&handoff); err != nil {
			http.Error(w, "bad handoff", 400)
			t.Error(err)
			return
		}
		calls.Add(1)
		result := agentservice.TextFactResult{
			RunID: handoff.RunID, ExecutionEpoch: handoff.ExecutionEpoch, GraphRevision: handoff.GraphRevision,
			Status: "insufficient_evidence",
			Coverage: agentservice.TextFactCoverage{ConversationID: f.conversation,
				Members: []agentservice.TextFactMember{{VideoID: f.video, VideoTitle: "fixture", VersionID: &f.version,
					Position: 1, Status: "no_published_index"}}},
			Evidence: []agentservice.TranscriptCitation{},
			Answer:   &agentservice.TextFactAnswer{Kind: "extractive", Message: "本轮未找到视频证据。", Excerpts: []agentservice.AnswerExcerpt{}},
			Collaboration: &agentservice.CollaborationReport{
				Roles: []agentservice.RoleReport{
					{Role: "coordinator", TaskID: "coordinate", Status: "completed"},
					{Role: "research", TaskID: "research", Status: "insufficient"},
					{Role: "organizer", TaskID: "organize", Status: "insufficient"},
				}, Frames: []agentservice.FrameCitation{}, Conflicts: []agentservice.EvidenceConflict{},
			},
		}
		if handoff.WebEnabled {
			result.WebLookup = &handoff.WebEnabled
		}
		if err := json.NewEncoder(w).Encode(result); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	client, err := agentservice.NewClient(server.URL, chatFixtureToken)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type chatWebFixture func(context.Context, string, func(context.Context) error) ([]weblookup.Page, string, error)

func (f chatWebFixture) Lookup(ctx context.Context, query string, authorize func(context.Context) error) ([]weblookup.Page, string, error) {
	if err := authorize(ctx); err != nil {
		return nil, "", err
	}
	return f(ctx, query, authorize)
}

func chatPageFixture() []weblookup.Page {
	return []weblookup.Page{{URL: "https://example.com/solar", Title: "光伏资料",
		Excerpt: "光伏电池将光能转换为电能。", FetchedAt: time.Now().UTC().Truncate(time.Microsecond)}}
}

func chatQuota(db *sql.DB, calls int64) *modelquota.Ledger {
	return modelquota.New(db, config.ModelQuotaConfig{Inflight: 4, DailyTokens: 100000, UserDailyTokens: 30000, RunCalls: calls})
}

func runOneChat(t *testing.T, repo *conversations.Repository, client *agentservice.Client) {
	t.Helper()
	if worked, err := repo.RunNextAgent(t.Context(), client); err != nil || !worked {
		t.Fatalf("chat worker did not finish its attempt: %v, %v", worked, err)
	}
}

func TestChatWebOptInPreservesSourceLabelsAndDegrades(t *testing.T) {
	f := newChatExecutionFixture(t)
	var graphCalls, webCalls, modelCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Client-Request-Id") == "" {
			t.Error("model received no reservation identity")
		}
		switch modelCalls.Add(1) {
		case 1:
			_, _ = io.WriteString(w, `{"model":"fixture","usage":{"total_tokens":19},
				"choices":[{"finish_reason":"stop","message":{"content":"模型的独立解释。"}}]}`)
		case 2:
			var request struct {
				Messages []struct{ Content string }
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 ||
				!strings.Contains(request.Messages[1].Content, chatPageFixture()[0].Excerpt) {
				t.Error("grounded answer model did not receive the saved webpage excerpt")
			}
			_, _ = io.WriteString(w, `{"model":"fixture",
				"choices":[{"finish_reason":"stop","message":{"content":"{\"claims\":[{\"text\":\"根据页面说明，光伏发电依靠光能。\",\"sources\":[1]}]}"}}]}`)
		case 4:
			_, _ = io.WriteString(w, `{"model":"fixture","choices":[{"finish_reason":"stop","message":{"content":"{\"claims\":[]}"}}]}`)
		default:
			http.Error(w, "fixture upstream unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer model.Close()
	supplement, err := summary.NewClient(model.URL, "", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{
		Quota: chatQuota(f.db, 1), Model: supplement,
		Web: chatWebFixture(func(_ context.Context, query string, _ func(context.Context) error) ([]weblookup.Page, string, error) {
			if query != "查找光伏原理的网页" {
				t.Errorf("unexpected provider query %q", query)
			}
			if webCalls.Add(1) != 2 {
				return chatPageFixture(), "completed", nil
			}
			return nil, "failed", nil
		}),
	})
	enabled, disabled := true, false
	run := f.ask(t, "default", nil)
	if replay := f.ask(t, "default", &disabled); replay != run {
		t.Fatal("explicit false changed the default idempotency key")
	}
	changed := request(f.handler, "POST", "/api/v1/conversations/"+f.conversation+"/messages", f.token, "default",
		map[string]any{"content": "查找光伏原理的网页", "web_enabled": true})
	wantStatus(t, changed, http.StatusConflict)
	runOneChat(t, repo, client)
	view := f.view(t, run)
	if view.WebEnabled || view.Result == nil || view.Result.Additions == nil || view.Result.Additions.WebStatus != "disabled" ||
		view.Result.Additions.Supplement != "模型的独立解释。" || view.Usage["actual"].Tokens != 19 || webCalls.Load() != 0 {
		t.Fatalf("disabled run or usage invalid: %+v", view)
	}
	assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM run_web_searches WHERE run_id = ?", run)

	run = f.ask(t, "opted-in", &enabled)
	runOneChat(t, repo, client)
	view = f.view(t, run)
	if !view.WebEnabled || view.Result == nil || view.Result.Additions == nil || view.Result.Additions.WebStatus != "completed" ||
		len(view.Result.Additions.WebSources) != 1 || len(view.Evidence) != 1 || view.Evidence[0]["kind"] != "web" ||
		len(view.Result.Answer.Excerpts) != 0 || view.Usage["estimated"].Calls != 1 {
		t.Fatalf("web result mixed its evidence types: %+v", view)
	}
	source := view.Result.Additions.WebSources[0]
	refs := view.Result.Additions.AnswerSources
	if len(refs) != 1 || refs[0] != (agentservice.AnswerSource{Kind: "web", ID: source.SourceID}) {
		t.Fatalf("model answer did not retain the verified source: %+v", refs)
	}
	if claims := view.Result.Additions.Claims; len(claims) != 1 || len(claims[0].Sources) != 1 || claims[0].Sources[0] != refs[0] {
		t.Fatalf("published claim lost its source: %+v", claims)
	}
	web := request(f.handler, "GET", "/api/v1/runs/"+run+"/web-sources/"+source.SourceID, f.token, "", nil)
	wantStatus(t, web, http.StatusOK)
	if saved := readResponse[conversations.WebSource](t, web); saved.Excerpt != chatPageFixture()[0].Excerpt || saved.FetchedAt.IsZero() {
		t.Fatalf("unexpected stored web evidence: %+v", saved)
	}
	assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM run_web_searches WHERE run_id = ? AND query = ? AND status = 'completed'",
		run, "查找光伏原理的网页")

	run = f.ask(t, "provider-failed", &enabled)
	runOneChat(t, repo, client)
	view = f.view(t, run)
	if view.Status != "partially_succeeded" || view.Result == nil || view.Result.Additions == nil ||
		view.Result.Additions.WebStatus != "failed" || view.Result.Answer.Message == "" || len(view.Evidence) != 0 ||
		view.Result.Additions.SupplementStatus != "failed" || view.Usage["unknown"].Calls != 1 {
		t.Fatalf("web failure discarded the base answer: %+v", view)
	}
	run = f.ask(t, "insufficient-evidence", &enabled)
	runOneChat(t, repo, client)
	view = f.view(t, run)
	if view.Status != "succeeded" || view.Result == nil || view.Result.Additions == nil ||
		view.Result.Additions.SupplementStatus != agentservice.SupplementInsufficientEvidence ||
		len(view.Result.Additions.AnswerSources) != 0 || len(view.Evidence) != 1 {
		t.Fatalf("explicit refusal was not published alongside the source material: %+v", view)
	}
}

func TestChatModelBudgetUsesFrozenRunLimit(t *testing.T) {
	f := newChatExecutionFixture(t)
	var graphCalls, modelCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		modelCalls.Add(1)
		http.Error(w, "budget should prevent the request", 500)
	}))
	defer server.Close()
	supplement, err := summary.NewClient(server.URL, "", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	ledger := chatQuota(f.db, 3)
	enabled := true
	run := f.ask(t, "freeze-model-limit", &enabled)
	dbExec(t, f.db, "UPDATE runs SET limits = JSON_SET(limits, '$.model_calls', 1) WHERE id = ?", run)
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{
		Quota: ledger, Model: supplement,
		Web: chatWebFixture(func(ctx context.Context, _ string, _ func(context.Context) error) ([]weblookup.Page, string, error) {
			meter := ledger.ForRun(f.owner, run, "research:embedding", 1)
			if _, err := meter.Reserve(ctx, "fixture-embedding", 25); err != nil {
				return nil, "", err
			}
			tokens := int64(12)
			return chatPageFixture(), "completed", meter.Report(ctx, modelquota.Usage{Tokens: &tokens}, false)
		}),
	})
	runOneChat(t, repo, client)
	view := f.view(t, run)
	if view.Status != "partially_succeeded" || view.Result == nil || view.Result.Additions == nil ||
		view.Result.Additions.SupplementStatus != "quota_limited" || modelCalls.Load() != 0 || view.Usage["actual"].Tokens != 12 {
		t.Fatalf("run exceeded its saved model budget: %+v", view)
	}
}

func TestChatCancelReleasesConversationAndSettlesLateUsage(t *testing.T) {
	f := newChatExecutionFixture(t)
	_, other := registerAndLogin(t, f.handler, map[string]string{"account": "chat-controls-other", "password": "fixture password"})
	var calls atomic.Int32
	client := f.fakeAgent(t, &calls)
	started, release := make(chan struct{}, 1), make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
			w.Header().Set("X-Request-Id", "provider-late")
			_, _ = io.WriteString(w, `{"model":"fixture","usage":{"total_tokens":71},
				"choices":[{"finish_reason":"stop","message":{"content":"迟到补充"}}]}`)
		case <-r.Context().Done():
		}
	}))
	defer model.Close()
	supplement, err := summary.NewClient(model.URL, "", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	ledger := chatQuota(f.db, 1)
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{Quota: ledger, Model: supplement})

	queued := f.ask(t, "queue-cancel", nil)
	endpoint := "/api/v1/runs/" + queued
	wantStatus(t, request(f.handler, "POST", endpoint+"/cancel", other, "", nil), http.StatusNotFound)
	for range 2 {
		wantStatus(t, request(f.handler, "POST", endpoint+"/cancel", f.token, "", nil), http.StatusAccepted)
	}
	assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM run_events WHERE run_id = ? AND event_type = 'run.cancelled' AND execution_epoch = 0", queued)
	if worked, err := repo.RunNextAgent(t.Context(), client); err != nil || worked || calls.Load() != 0 {
		t.Fatalf("cancelled queued run executed: %v, %v", worked, err)
	}
	run := f.ask(t, "active-cancel", nil)
	workerErr := make(chan error, 1)
	go func() {
		_, err := repo.RunNextAgent(t.Context(), client)
		workerErr <- err
	}()
	awaitChat(t, started)
	wantStatus(t, request(f.handler, "POST", "/api/v1/runs/"+run+"/cancel", f.token, "", nil), http.StatusAccepted)
	assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM model_call_reservations WHERE run_id = ? AND status = 'reserved'", run)
	dbExec(t, f.db, "UPDATE model_call_reservations SET deadline_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE run_id = ?", run)
	if unknown, err := ledger.Unknown(t.Context()); err != nil || len(unknown) != 1 || unknown[0].RunID != run || unknown[0].ExecutionEpoch != 1 {
		t.Fatalf("cancelled run missing from usage reconciliation: %+v, %v", unknown, err)
	}
	if view := f.view(t, run); view.Usage["unknown"].Calls != 1 || view.Usage["unknown"].Tokens == 0 {
		t.Fatalf("unknown reservation was not exposed with its estimate: %+v", view.Usage)
	}
	_ = f.ask(t, "follow-up-after-cancel", nil)
	close(release)
	awaitChatWorker(t, workerErr)
	view := f.view(t, run)
	if view.Status != "cancelled" || view.Result != nil || view.Usage["actual"].Tokens != 71 {
		t.Fatalf("cancelled run published or lost its provider settlement: %+v", view)
	}
	assertSQLCount(t, f.db, 2, "SELECT COUNT(*) FROM run_events WHERE run_id = ? AND event_type IN ('run.cancel_requested','run.cancelled') AND execution_epoch = 1", run)
	assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM generated_outputs WHERE run_id = ?", run)
	assertSQLCount(t, f.db, 2, `SELECT COUNT(*) FROM usage_events e JOIN model_call_reservations r ON e.reservation_id = r.id
		WHERE r.run_id = ? AND e.status IN ('unknown','settled')`, run)
}

func TestChatCheckpointRecoveryFencesAnExpiredAttempt(t *testing.T) {
	port := os.Getenv("TASK_TEST_REDIS_PORT")
	if port == "" {
		t.Skip("requires an isolated Redis instance")
	}
	cache := redis.NewClient(&redis.Options{Addr: "127.0.0.1:" + port, MaxRetries: -1})
	defer cache.Close()
	f := newChatExecutionFixture(t)
	var graphCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	for _, scenario := range []struct{ name, recovery string }{{"accepted", "restored"}, {"corrupt", "restarted"}, {"revoked", "restarted"}} {
		t.Run(scenario.name, func(t *testing.T) {
			entered, release := make(chan struct{}, 1), make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			var calls atomic.Int32
			repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{Checkpoints: cache,
				Web: chatWebFixture(func(_ context.Context, _ string, _ func(context.Context) error) ([]weblookup.Page, string, error) {
					if calls.Add(1) == 1 {
						entered <- struct{}{}
						<-release
					}
					return chatPageFixture(), "completed", nil
				})})
			enabled := true
			run := f.ask(t, scenario.name, &enabled)
			before := graphCalls.Load()
			workerErr := make(chan error, 1)
			go func() {
				_, err := repo.RunNextAgent(t.Context(), client)
				workerErr <- err
			}()
			awaitChat(t, entered)
			var digest string
			if err := f.db.QueryRow("SELECT accepted_checkpoint_sha256 FROM run_attempts WHERE run_id = ? AND execution_epoch = 1", run).
				Scan(&digest); err != nil {
				t.Fatal(err)
			}
			key := "video-assistant:chat-checkpoint:v1:" + run + ":1:" + agentservice.CollaborationRevision + ":" + digest
			t.Cleanup(func() { _ = cache.Del(context.Background(), key).Err() })
			if scenario.name == "corrupt" {
				if err := cache.Set(t.Context(), key, "invalid", time.Minute).Err(); err != nil {
					t.Fatal(err)
				}
			}
			if scenario.name == "revoked" {
				if _, err := cache.Get(t.Context(), key).Result(); err != nil {
					t.Fatalf("the revoked source fixture needs a valid cached checkpoint: %v", err)
				}
				dbExec(t, f.db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", f.video)
			}
			dbExec(t, f.db, "UPDATE runs SET lease_expires_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", run)
			runOneChat(t, repo, client)
			close(release)
			awaitChatWorker(t, workerErr)
			if scenario.name == "revoked" {
				assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM runs WHERE id = ? AND execution_epoch = 2 AND status = 'failed'", run)
				assertSQLCount(t, f.db, 1, `SELECT COUNT(*) FROM run_events WHERE run_id = ? AND execution_epoch = 2
					AND event_type = 'run.retrying' AND payload->>'$.checkpoint' = 'restarted'`, run)
				assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM generated_outputs WHERE run_id = ?", run)
				assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM web_sources WHERE run_id = ?", run)
				return
			}
			view := f.view(t, run)
			if view.Status != "succeeded" || view.Result == nil || view.Result.ExecutionEpoch != 2 ||
				view.Result.Additions == nil || len(view.Result.Additions.WebSources) != 1 {
				t.Fatalf("invalid recovered run: %+v", view)
			}
			want := int32(1)
			if scenario.name == "corrupt" {
				want = 2
			}
			if graphCalls.Load()-before != want {
				t.Fatalf("graph executed %d times, want %d", graphCalls.Load()-before, want)
			}
			events := request(f.handler, "GET", "/api/v1/runs/"+run+"/events", f.token, "", nil)
			if !strings.Contains(events.Body.String(), `"checkpoint":"`+scenario.recovery+`"`) {
				t.Fatalf("missing recovery event: %s", events.Body.String())
			}
			assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM run_attempts WHERE run_id = ? AND execution_epoch = 1 AND status = 'lease_expired'", run)
			assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM web_sources WHERE run_id = ? AND execution_epoch = 1", run)
		})
	}
}

func awaitChat(t *testing.T, ready <-chan struct{}) {
	t.Helper()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("chat worker did not reach its blocking fixture")
	}
}

func awaitChatWorker(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("chat worker did not return")
	}
}

func TestChatLeaseRenewalKeepsLongAttemptAlive(t *testing.T) {
	f := newChatExecutionFixture(t)
	var graphCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{
		LeaseDuration: time.Second, RenewInterval: 200 * time.Millisecond,
		Web: chatWebFixture(func(_ context.Context, _ string, _ func(context.Context) error) ([]weblookup.Page, string, error) {
			time.Sleep(2 * time.Second)
			return chatPageFixture(), "completed", nil
		}),
	})
	enabled := true
	run := f.ask(t, "lease-renewal", &enabled)
	runOneChat(t, repo, client)
	view := f.view(t, run)
	if view.Status != "succeeded" || view.Result == nil || view.Result.ExecutionEpoch != 1 {
		t.Fatalf("a long attempt did not survive on its renewed lease: %+v", view)
	}
	if graphCalls.Load() != 1 {
		t.Fatalf("graph executed %d times, want 1", graphCalls.Load())
	}
	var heartbeat sql.NullTime
	if err := f.db.QueryRow("SELECT heartbeat_at FROM run_attempts WHERE run_id = ? AND execution_epoch = 1", run).
		Scan(&heartbeat); err != nil || !heartbeat.Valid {
		t.Fatalf("renewal did not record a heartbeat: %v", err)
	}
	assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM run_events WHERE run_id = ? AND event_type = 'run.retrying'", run)
}

func TestChatExpiredLeaseIsReclaimedAndOldEpochCannotCommit(t *testing.T) {
	f := newChatExecutionFixture(t)
	var graphCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var webCalls atomic.Int32
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{
		Web: chatWebFixture(func(_ context.Context, _ string, _ func(context.Context) error) ([]weblookup.Page, string, error) {
			if webCalls.Add(1) == 1 {
				entered <- struct{}{}
				<-release
			}
			return chatPageFixture(), "completed", nil
		}),
	})
	enabled := true
	run := f.ask(t, "lease-reclaim", &enabled)
	workerErr := make(chan error, 1)
	go func() {
		_, err := repo.RunNextAgent(t.Context(), client)
		workerErr <- err
	}()
	awaitChat(t, entered)
	dbExec(t, f.db, "UPDATE runs SET lease_expires_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", run)
	runOneChat(t, repo, client)
	close(release)
	awaitChatWorker(t, workerErr)
	view := f.view(t, run)
	if view.Status != "succeeded" || view.Result == nil || view.Result.ExecutionEpoch != 2 {
		t.Fatalf("the reclaimed attempt did not publish its answer: %+v", view)
	}
	if graphCalls.Load() != 2 {
		t.Fatalf("graph executed %d times, want 2", graphCalls.Load())
	}
	assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM run_attempts WHERE run_id = ? AND execution_epoch = 1 AND status = 'lease_expired'", run)
	assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM generated_outputs WHERE run_id = ?", run)
	assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM web_sources WHERE run_id = ? AND execution_epoch = 1", run)
}

func TestChatDeadlineTerminatesQueuedRun(t *testing.T) {
	f := newChatExecutionFixture(t)
	var graphCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{})
	run := f.ask(t, "deadline-queued", nil)
	dbExec(t, f.db, "UPDATE runs SET deadline_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", run)
	runOneChat(t, repo, client)
	view := f.view(t, run)
	if view.Status != "failed" || graphCalls.Load() != 0 {
		t.Fatalf("a run past its deadline still executed: %+v", view)
	}
	assertSQLCount(t, f.db, 1, `SELECT COUNT(*) FROM run_events WHERE run_id = ? AND event_type = 'run.failed'
		AND payload->>'$.code' = 'AGENT_DEADLINE_EXCEEDED'`, run)
	assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM conversations WHERE id = ? AND active_run_id IS NOT NULL", f.conversation)
	assertSQLCount(t, f.db, 0, "SELECT COUNT(*) FROM runs WHERE id = ? AND lease_expires_at IS NOT NULL", run)
}

func TestChatAttemptLimitTerminatesRun(t *testing.T) {
	f := newChatExecutionFixture(t)
	var graphCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var webCalls atomic.Int32
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{
		MaxEpochs: 1,
		Web: chatWebFixture(func(_ context.Context, _ string, _ func(context.Context) error) ([]weblookup.Page, string, error) {
			if webCalls.Add(1) == 1 {
				entered <- struct{}{}
				<-release
			}
			return chatPageFixture(), "completed", nil
		}),
	})
	enabled := true
	run := f.ask(t, "attempt-limit", &enabled)
	workerErr := make(chan error, 1)
	go func() {
		_, err := repo.RunNextAgent(t.Context(), client)
		workerErr <- err
	}()
	awaitChat(t, entered)
	dbExec(t, f.db, "UPDATE runs SET lease_expires_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", run)
	runOneChat(t, repo, client)
	close(release)
	awaitChatWorker(t, workerErr)
	view := f.view(t, run)
	if view.Status != "failed" || graphCalls.Load() != 1 {
		t.Fatalf("the attempt limit did not stop the run: %+v", view)
	}
	assertSQLCount(t, f.db, 1, `SELECT COUNT(*) FROM run_events WHERE run_id = ? AND event_type = 'run.failed'
		AND payload->>'$.code' = 'AGENT_ATTEMPT_LIMIT_EXCEEDED'`, run)
	assertSQLCount(t, f.db, 1, "SELECT COUNT(*) FROM run_attempts WHERE run_id = ? AND execution_epoch = 1 AND status = 'lease_expired'", run)
}

func TestChatBoundaryTerminationLeavesNoDanglingReservation(t *testing.T) {
	f := newChatExecutionFixture(t)
	var graphCalls atomic.Int32
	client := f.fakeAgent(t, &graphCalls)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	ledger := chatQuota(f.db, 3)
	var run string
	repo := conversations.NewRepository(testGORM(t, f.db)).WithAgentExecution(conversations.AgentExecution{
		Quota: ledger,
		Web: chatWebFixture(func(ctx context.Context, _ string, _ func(context.Context) error) ([]weblookup.Page, string, error) {
			meter := ledger.ForRun(f.owner, run, "research:embedding", 1)
			if _, err := meter.Reserve(ctx, "fixture-embedding", 25); err != nil {
				return nil, "", err
			}
			entered <- struct{}{}
			<-release
			return chatPageFixture(), "completed", nil
		}),
	})
	enabled := true
	run = f.ask(t, "dangling-reservation", &enabled)
	workerErr := make(chan error, 1)
	go func() {
		_, err := repo.RunNextAgent(t.Context(), client)
		workerErr <- err
	}()
	awaitChat(t, entered)
	dbExec(t, f.db, `UPDATE runs SET lease_expires_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)),
		deadline_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?`, run)
	runOneChat(t, repo, client)
	close(release)
	awaitChatWorker(t, workerErr)
	dbExec(t, f.db, "UPDATE model_call_reservations SET deadline_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE run_id = ?", run)
	unknown, err := ledger.Unknown(t.Context())
	if err != nil || len(unknown) != 1 || unknown[0].RunID != run {
		t.Fatalf("the terminated run left an unreconciled reservation: %+v, %v", unknown, err)
	}
	view := f.view(t, run)
	if view.Status != "failed" || view.Usage["unknown"].Calls != 1 {
		t.Fatalf("the terminated run did not expose its unknown usage: %+v", view)
	}
}
