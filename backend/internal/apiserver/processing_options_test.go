package apiserver

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
)

func TestSelectedSummaryAndProcessingOptionSupplement(t *testing.T) {
	db, files, _ := ingestFixture(t)
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if uuid.Validate(r.Header.Get("X-Client-Request-Id")) != nil {
			t.Error("missing model reservation ID")
		}
		if call == 2 {
			w.Header().Set("X-Request-Id", "fixture-interrupted")
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "{}")
			return
		}
		w.Header().Set("X-Request-Id", "fixture-successful")
		_, _ = io.WriteString(w, `{"model":"fixture-text","usage":{"total_tokens":47},"choices":[{"finish_reason":"stop","message":{"content":"文字稿摘要"}}]}`)
	}))
	defer model.Close()
	client, err := summary.NewClient(model.URL+"/v1", "", "fixture-text")
	if err != nil {
		t.Fatal(err)
	}
	ledger := modelquota.New(db, config.ModelQuotaConfig{Inflight: 2, DailyTokens: 10000, UserDailyTokens: 5000})
	repo := tasks.NewRepository(testGORM(t, db)).WithSummaryPlanner(client).WithModelLedger(ledger)
	worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle, nil).WithSummaryClient(client)
	handler := testHandlerWithPlanner(t, db, io.Discard, files, client)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "plan-owner", "password": "fixture password"})
	_, otherToken := registerAndLogin(t, handler, map[string]string{"account": "plan-outsider", "password": "fixture password"})
	ctx := t.Context()
	process := func(id string) {
		t.Helper()
		payload, err := json.Marshal(loadDelivery(t, db, id))
		if err != nil {
			t.Fatal(err)
		}
		if err := worker.ProcessTask(ctx, asynq.NewTask(tasks.EventType, payload)); err != nil {
			t.Fatal(err)
		}
	}
	confirm := func(option, idempotencyKey string) (ingest.Video, ingest.Selection) {
		t.Helper()
		upload := declareUpload(t, handler, token, "upload-"+idempotencyKey, subrip, []byte(srtA))
		wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 204)
		selection := ingest.Selection{UploadID: upload.ID, SourceKind: "subtitle", Title: option, ProcessingOptions: []string{option}}
		reply := request(handler, "POST", "/api/v1/videos", token, idempotencyKey, selection)
		wantStatus(t, reply, 202)
		video := readResponse[ingest.Video](t, reply)
		if len(video.TaskIDs) != 1 || video.Transcript == nil {
			t.Fatalf("unexpected initial video %+v", video)
		}
		process(video.TaskIDs[0])
		return video, selection
	}
	initial, _ := confirm("summary", "summary-initial")
	path := "/api/v1/videos/" + initial.ID
	reply := request(handler, "GET", path, token, "", nil)
	wantStatus(t, reply, 200)
	prepared := readResponse[ingest.Video](t, reply)
	if len(prepared.TaskIDs) != 2 || len(prepared.ProcessingPlan.Stages) != 2 || prepared.ProcessingPlan.Stages[1].Stage != tasks.StageSummary {
		t.Fatalf("summary should be independently scheduled, got %+v", prepared)
	}
	process(prepared.TaskIDs[1])
	wantTaskStatus(t, handler, "/api/v1/tasks/"+prepared.TaskIDs[1], token, "succeeded")
	wantStatus(t, request(handler, "GET", path+"/summary", token, "", nil), 200)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM usage_events WHERE status='settled' AND usage_source='provider' AND tokens=47")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")

	video, original := confirm("qa_index", "supplemented")
	path = "/api/v1/videos/" + video.ID
	reply = request(handler, "GET", path, token, "", nil)
	wantStatus(t, reply, 200)
	if got := readResponse[ingest.Video](t, reply); len(got.TaskIDs) != 1 {
		t.Fatalf("unexpected unselected task %+v", got)
	}
	version := video.Transcript.VersionID
	optionPath := path + "/versions/" + version + "/processing-options"
	options := map[string][]string{"processing_options": {"summary", "key_points", "illustrated_note"}}
	wantStatus(t, request(handler, "PUT", optionPath, otherToken, "", options), 404)
	wantStatus(t, request(handler, "PUT", path+"/versions/"+uuid.NewString()+"/processing-options", token, "", options), 409)
	var summaryID, chaptersID string
	for range 2 {
		reply = request(handler, "PUT", optionPath, token, "", options)
		wantStatus(t, reply, 200)
		added := readResponse[ingest.Video](t, reply)
		if added.Transcript.VersionID != version || added.Transcript.Status != "available" || len(added.TaskIDs) != 3 ||
			len(added.ProcessingPlan.Stages) != 8 || !slices.ContainsFunc(added.ProcessingPlan.Stages, func(s tasks.PlannedStage) bool { return s.Stage == "chapters" }) {
			t.Fatalf("supplement did not reuse the original version and merge stages: %+v", added)
		}
		if summaryID != "" && (summaryID != added.Products["summary"].TaskID || chaptersID != added.Products["chapters"].TaskID) {
			t.Fatal("supplement created duplicate summary or chapter tasks")
		}
		summaryID, chaptersID = added.Products["summary"].TaskID, added.Products["chapters"].TaskID
	}
	wantStatus(t, request(handler, "POST", "/api/v1/videos", token, "reconfirm-with-new-key", original), 202)
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM segments WHERE modality='transcript'")
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM processing_tasks WHERE stage='ingest_prepare'")
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM outbox_events o JOIN processing_tasks t ON t.id=o.aggregate_id WHERE t.stage='summary'")
	process(summaryID)
	state, err := repo.Get(ctx, owner.ID, summaryID)
	if err != nil || state.Status != "failed" || state.ErrorCode == nil || *state.ErrorCode != "SUMMARY_MODEL_RESPONSE_UNKNOWN" {
		t.Fatalf("unexpected interrupted summary state %+v, %v", state, err)
	}
	process(chaptersID)
	wantTaskStatus(t, handler, "/api/v1/tasks/"+chaptersID, token, "succeeded")
	wantStatus(t, request(handler, "GET", path+"/chapters", token, "", nil), 200)
	pending, err := ledger.Unknown(ctx)
	if err != nil || len(pending) != 1 || pending[0].TaskID != summaryID || pending[0].ProviderRequestID != "fixture-interrupted" {
		t.Fatalf("unexpected unresolved accounting %+v, %v", pending, err)
	}
	for range 2 {
		if err := ledger.Reconcile(ctx, pending[0].ID, 32, "fixture-interrupted"); err != nil {
			t.Fatal(err)
		}
	}
	if err := ledger.Reconcile(ctx, pending[0].ID, 33, "fixture-interrupted"); !errors.Is(err, modelquota.ErrUsageConflict) {
		t.Fatalf("contradictory reconciliation was accepted: %v", err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM usage_events WHERE status='settled' AND usage_source='reconciled' AND tokens=32")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM transcript_summaries")

	plain, _ := confirm("text_note", "text-note")
	plainPath := "/api/v1/videos/" + plain.ID
	plainVersion := plain.Transcript.VersionID
	view := func() ingest.Video {
		t.Helper()
		reply := request(handler, "GET", plainPath, token, "", nil)
		wantStatus(t, reply, 200)
		return readResponse[ingest.Video](t, reply)
	}
	process(view().Products["chapters"].TaskID)
	process(view().Products["illustrated_note"].TaskID)
	reply = request(handler, "GET", plainPath+"/illustrated-note", token, "", nil)
	wantStatus(t, reply, 200)
	note := readResponse[tasks.NoteDocument](t, reply)
	if note.Generator != tasks.TextNoteGenerator || len(note.Chapters) == 0 || len(note.Chapters[0].Blocks) == 0 ||
		note.Chapters[0].Blocks[0].Kind != "excerpt" || view().Products["visual_evidence"].Status != "not_selected" {
		t.Fatalf("text note should provide subtitle evidence without screenshot tasks: %+v", note)
	}
	// Simulate a transcript beyond the former 24 KiB limit without calling the fixture model.
	dbExec(t, db, "UPDATE segments SET content = REPEAT('x', 30000) WHERE version_id = ?", plainVersion)
	reply = request(handler, "PUT", plainPath+"/versions/"+plainVersion+"/processing-options", token, "", map[string][]string{
		"processing_options": {"summary"},
	})
	wantStatus(t, reply, 200)
	if got := readResponse[ingest.Video](t, reply).Products["summary"]; got.TaskID == "" {
		t.Fatalf("long transcript summary did not enter the queue: %+v", got)
	}
}

func TestModelQuotaSerializesReservationsAndRecoversUnknown(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "quota-owner", "password": "fixture password"})
	repo := tasks.NewRepository(testGORM(t, db))
	_, source := queuedSource(t, db, handler, token, srtA)
	version := claim(t, repo, source).VersionID
	newAttempt := func(key string) *tasks.Attempt {
		t.Helper()
		d := tasks.Delivery{TaskID: uuid.NewString(), EventID: uuid.NewString()}
		dbExec(t, db, `INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, dispatch_id)
			VALUES (?, ?, ?, ?, ?, ?)`, d.TaskID, owner.ID, version, tasks.StageSummary, key, d.EventID)
		return claim(t, repo, d)
	}
	first, second := newAttempt("first"), newAttempt("second")
	limits := config.ModelQuotaConfig{Inflight: 1, DailyTokens: 20, UserDailyTokens: 10}
	ctx := t.Context()
	ledger := modelquota.New(db, limits)
	otherWorker := modelquota.New(db, limits)
	type reservationResult struct {
		id, taskID string
		err        error
	}
	ready := make(chan struct{})
	results := make(chan reservationResult, 2)
	reserve := func(store *modelquota.Ledger, attempt *tasks.Attempt) {
		<-ready
		id, err := store.ForAttempt(owner.ID, attempt.TaskID, attempt.ID, attempt.Epoch).Reserve(ctx, "fixture", 7)
		results <- reservationResult{id, attempt.TaskID, err}
	}
	go reserve(ledger, first)
	go reserve(otherWorker, second)
	close(ready)
	winner, rejected := <-results, <-results
	if winner.err != nil {
		winner, rejected = rejected, winner
	}
	if winner.err != nil || !errors.Is(rejected.err, modelquota.ErrQuotaExceeded) {
		t.Fatalf("expected one slot to be reserved, got %+v and %+v", winner, rejected)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM model_call_reservations WHERE status='reserved'")
	if _, err := repo.Cancel(ctx, owner.ID, winner.taskID); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "UPDATE model_call_reservations SET deadline_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", winner.id)
	unknown, err := ledger.Unknown(ctx)
	if err != nil || len(unknown) != 1 || unknown[0].ID != winner.id || unknown[0].EstimatedTokens != 7 {
		t.Fatalf("expired reservation was not retained for accounting: %+v, %v", unknown, err)
	}
	// 旧代次的供应商用量在租约结束后也能结算。
	winnerAttempt, losingAttempt := first, second
	if first.ID != winner.id {
		winnerAttempt, losingAttempt = second, first
	}
	if err := repo.Finish(ctx, *winnerAttempt, tasks.Outcome{}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Renew(ctx, *losingAttempt, time.Minute); err != nil {
		t.Fatal(err)
	}
	losingMeter := ledger.ForAttempt(owner.ID, losingAttempt.TaskID, losingAttempt.ID, losingAttempt.Epoch)
	if _, err := losingMeter.Reserve(ctx, "fixture", 7); !errors.Is(err, modelquota.ErrQuotaExceeded) {
		t.Fatalf("unknown usage should keep its estimate against the daily limit: %v", err)
	}
	winnerMeter := ledger.ForAttempt(owner.ID, winnerAttempt.TaskID, winnerAttempt.ID, winnerAttempt.Epoch)
	if err := winnerMeter.Report(ctx, modelquota.Usage{ProviderRequestID: "late-receipt"}, true); err != nil {
		t.Fatal(err)
	}
	unknown, err = ledger.Unknown(ctx)
	if err != nil || len(unknown) != 1 || unknown[0].ProviderRequestID != "late-receipt" {
		t.Fatalf("missing late provider request ID: %+v, %v", unknown, err)
	}
	actual := int64(2)
	if err := winnerMeter.Report(ctx, modelquota.Usage{Tokens: &actual}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := losingMeter.Reserve(ctx, "fixture", 7); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM usage_events WHERE status='unknown' AND tokens=7")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM usage_events WHERE status='settled' AND tokens=2")
}

func TestInteractiveModelSlotSurvivesBackgroundSaturation(t *testing.T) {
	f := newChatExecutionFixture(t)
	ctx := t.Context()
	chat := f.ask(t, "online", nil)
	opened := request(f.handler, "POST", "/api/v1/videos/"+f.video+"/conversations", f.token, "quota-eval",
		map[string]string{"version_id": f.version})
	wantStatus(t, opened, 201)
	evaluationFixture := f
	evaluationFixture.conversation = readResponse[conversations.Conversation](t, opened).ID
	evaluation := evaluationFixture.ask(t, "background", nil)
	dbExec(t, f.db, "UPDATE runs SET kind = 'evaluation' WHERE id = ?", evaluation)
	for _, id := range []string{chat, evaluation} {
		dbExec(t, f.db, `UPDATE runs SET status = 'running', execution_epoch = 1,
			lease_expires_at = TIMESTAMPADD(SECOND, 60, UTC_TIMESTAMP(6)) WHERE id = ?`, id)
		dbExec(t, f.db, `INSERT INTO run_attempts (run_id, execution_epoch, graph_revision)
			SELECT id, execution_epoch, graph_revision FROM runs WHERE id = ?`, id)
	}
	repo := tasks.NewRepository(testGORM(t, f.db))
	newBackgroundTask := func(key string) *tasks.Attempt {
		delivery := tasks.Delivery{TaskID: uuid.NewString(), EventID: uuid.NewString()}
		dbExec(t, f.db, `INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, dispatch_id)
			VALUES (?, ?, ?, ?, ?, ?)`, delivery.TaskID, f.owner, f.version, tasks.StageSummary, key, delivery.EventID)
		return claim(t, repo, delivery)
	}
	ledger := modelquota.New(f.db, config.ModelQuotaConfig{
		Inflight: 3, InteractiveReserve: 1, DailyTokens: 1000, UserDailyTokens: 1000, RunCalls: 12,
	})
	background := newBackgroundTask("background-first")
	if _, err := ledger.ForAttempt(f.owner, background.TaskID, background.ID, background.Epoch).Reserve(ctx, "fixture", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.ForRun(f.owner, evaluation, "evaluation:embedding", 1).Reserve(ctx, "fixture", 5); err != nil {
		t.Fatal(err)
	}
	blocked := newBackgroundTask("background-blocked")
	_, taskErr := ledger.ForAttempt(f.owner, blocked.TaskID, blocked.ID, blocked.Epoch).Reserve(ctx, "fixture", 5)
	_, evalErr := ledger.ForRun(f.owner, evaluation, "evaluation:another", 1).Reserve(ctx, "fixture", 5)
	if !errors.Is(taskErr, modelquota.ErrQuotaExceeded) || !errors.Is(evalErr, modelquota.ErrQuotaExceeded) {
		t.Fatalf("background used the interactive slot: task %v, evaluation %v", taskErr, evalErr)
	}
	if _, err := ledger.ForRun(f.owner, chat, "online:embedding", 1).Reserve(ctx, "fixture", 5); err != nil {
		t.Fatalf("online run could not reserve its slot: %v", err)
	}
	if _, err := ledger.ForRun(f.owner, chat, "online:another", 1).Reserve(ctx, "fixture", 5); !errors.Is(err, modelquota.ErrQuotaExceeded) {
		t.Fatalf("online run exceeded the global limit: %v", err)
	}
	assertSQLCount(t, f.db, 3, "SELECT COUNT(*) FROM model_call_reservations WHERE status = 'reserved'")
}
