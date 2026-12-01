package apiserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/migrations"
)

func TestRunSnapshotProvidesCoverageAndExactCrossVideoEvidence(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "run-scope-owner", "password": "fixture password"})
	other, outsider := registerAndLogin(t, handler, map[string]string{"account": "run-scope-other", "password": "fixture password"})
	a, b, pending := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	first := seedConversationSource(t, db, files, a, 1, "第一个视频的同时间字幕", 50)
	second := seedConversationSource(t, db, files, b, 1, "第二个视频的同时间字幕", 150)
	aBuild := insertSearchableTestTranscriptBuild(t, db, owner.ID, first.version, first.cue)
	bBuild := insertSearchableTestTranscriptBuild(t, db, owner.ID, second.version, second.cue)
	dbExec(t, db, `INSERT INTO index_publications (version_id, modality, build_id)
		VALUES (?, 'transcript', ?), (?, 'transcript', ?)`, first.version, aBuild, second.version, bBuild)
	created := request(handler, "POST", collectionsURL, token, "run-scope", map[string]string{"title": "两段视频"})
	wantStatus(t, created, http.StatusCreated)
	collection := collectionsURL + "/" + readResponse[collections.Collection](t, created).ID
	var revision uint64
	for _, video := range []string{a, b, pending} {
		added := request(handler, "PUT", collection+"/items/"+video, token, "", nil)
		wantStatus(t, added, http.StatusOK)
		revision = readResponse[collections.Collection](t, added).Revision
	}
	opened := request(handler, "POST", collection+"/conversations", token, "run-scope", map[string]uint64{"revision": revision})
	wantStatus(t, opened, http.StatusCreated)
	conversation := readResponse[conversations.CollectionConversation](t, opened).ID
	repo := conversations.NewRepository(testGORM(t, db))
	input := conversations.PrepareRunInput{
		Question: "比较两段素材", GraphRevision: "fixture-1",
		SearchLimits: conversations.RunSearchLimits{MemberLimit: 2, HitsPerMember: 1},
	}
	run, err := repo.PrepareRun(t.Context(), owner.ID, conversation, "first-run", input)
	if err != nil || uuid.Validate(run.ID) != nil || run.Status != "queued" || run.ConversationID != conversation || run.GraphRevision != input.GraphRevision {
		t.Fatalf("unexpected prepared run: %+v, error %v", run, err)
	}
	assertSQLCount(t, db, 1, `SELECT COUNT(*) FROM runs WHERE id = ? AND version_id IS NULL
		AND JSON_UNQUOTE(JSON_EXTRACT(input_snapshot, '$.question')) = ?`, run.ID, input.Question)

	replacement := insertSearchableTestTranscriptBuild(t, db, owner.ID, first.version, first.cue)
	dbExec(t, db, "UPDATE index_publications SET build_id = ?, revision = 2 WHERE version_id = ?", replacement, first.version)
	type indexedSource struct{ build, version, segment string }
	builds := map[string]indexedSource{}
	for _, source := range []indexedSource{{aBuild, first.version, first.cue}, {bBuild, second.version, second.cue}} {
		filter := fmt.Sprintf(`index_build_id == "%s" and owner_id == "%s" and version_id == "%s" and modality == "transcript"`,
			source.build, owner.ID, source.version)
		builds[filter] = source
	}
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any = map[string]any{}
		switch r.URL.Path {
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]any{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/search":
			var input struct {
				Filter string
				Limit  int
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				http.Error(w, "fixture request is invalid", http.StatusBadRequest)
				return
			}
			source, ok := builds[input.Filter]
			if !ok || input.Limit != 1 {
				t.Errorf("search ignored the stored build or limit: %+v", input)
				http.Error(w, "fixture request is out of scope", http.StatusBadRequest)
				return
			}
			data = []any{map[string]any{
				"vector_id": source.build + ":" + source.segment, "segment_id": source.segment,
				"owner_id": owner.ID, "version_id": source.version, "index_build_id": source.build, "modality": "transcript", "distance": 0.9,
			}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(milvus.Close)
	repo = conversations.NewRepository(testGORM(t, db))
	search := func(user string) (conversations.ManifestTranscriptScopeResult, error) {
		return repo.SearchRunTranscript(t.Context(), user, run.ID, input.Question, milvus.URL, nil)
	}
	if result, err := search(other.ID); !errors.Is(err, conversations.ErrNotFound) || len(result.Members) != 0 {
		t.Fatalf("another owner received run coverage: %+v, %v", result, err)
	}
	result, err := search(owner.ID)
	if err != nil || result.ConversationID != conversation || len(result.Members) != 3 || result.Members[2].Status != "no_version" {
		t.Fatalf("unexpected run search coverage: %+v, %v", result, err)
	}

	base := "/api/v1/runs/" + run.ID
	for i, expected := range []struct {
		video, build string
		source       conversationSource
	}{{a, aBuild, first}, {b, bBuild, second}} {
		prefix := base + "/videos/" + expected.video
		member := result.Members[i]
		if member.VideoID != expected.video || member.Status != "searched" || member.Result == nil ||
			member.Result.BuildID != expected.build || len(member.Result.Hits) != 1 {
			t.Fatalf("unexpected run member: %+v", member)
		}
		hit := member.Result.Hits[0]
		reply := request(handler, "GET", prefix+"/evidence/transcript/"+hit.SegmentID, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		cue := readResponse[ingest.SourceEvidence](t, reply)
		if cue.Kind != "transcript" || cue.VideoID != expected.video || cue.VersionID != expected.source.version ||
			cue.Text == nil || *cue.Text != expected.source.text || cue.StartMS == nil || *cue.StartMS != 750 || cue.EndMS == nil || *cue.EndMS != 1250 {
			t.Fatalf("unexpected run transcript: %+v", cue)
		}
		frameReply := request(handler, "GET", prefix+"/evidence/frame/"+expected.source.frame, token, "", nil)
		wantStatus(t, frameReply, http.StatusOK)
		frame := readResponse[ingest.SourceEvidence](t, frameReply)
		if frame.Kind != "frame" || frame.VideoID != expected.video || frame.VersionID != expected.source.version ||
			frame.TimestampUS == nil || *frame.TimestampUS != 875321 || frame.ImageURL != prefix+"/frames/"+expected.source.frame+"/image" {
			t.Fatalf("unexpected run frame: %+v", frame)
		}
		image := request(handler, "GET", frame.ImageURL, token, "", nil)
		wantStatus(t, image, http.StatusOK)
		if image.Header().Get("Cache-Control") != "private, no-store" || !bytes.Equal(image.Body.Bytes(), expected.source.jpeg) {
			t.Fatal("run evidence did not serve its original frame")
		}
	}

	webID := uuid.NewString()
	dbExec(t, db, `INSERT INTO web_sources (run_id, id, url, excerpt, fetched_at)
		VALUES (?, ?, 'https://example.invalid/reference', '历史网页片段', UTC_TIMESTAMP(6))`, run.ID, webID)
	web := request(handler, "GET", base+"/web-sources/"+webID, token, "", nil)
	wantStatus(t, web, http.StatusOK)
	if got := readResponse[conversations.WebSource](t, web); got.Kind != "web" || got.Excerpt != "历史网页片段" {
		t.Fatalf("unexpected web reference: %+v", got)
	}
	aCue := base + "/videos/" + a + "/evidence/transcript/" + first.cue
	aImage := base + "/videos/" + a + "/frames/" + first.frame + "/image"
	wantStatus(t, request(handler, "GET", aCue, outsider, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", aImage, "", "", nil), http.StatusUnauthorized)
	wantStatus(t, request(handler, "GET", base+"/videos/"+b+"/evidence/transcript/"+first.cue, token, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "DELETE", collection+"/items/"+a, token, "", nil), http.StatusNoContent)
	wantStatus(t, request(handler, "PUT", collection+"/items/"+a, token, "", nil), http.StatusOK)
	for _, path := range []string{aCue, aImage, base + "/web-sources/" + webID} {
		wantStatus(t, request(handler, "GET", path, token, "", nil), http.StatusNotFound)
	}
	result, err = search(owner.ID)
	if err != nil || result.InaccessibleMemberCount != 1 || len(result.Members) != 2 || result.Members[0].VideoID != b {
		t.Fatalf("run search kept a re-added member: %+v, %v", result, err)
	}
}

func TestConversationRunMigrationPreservesLegacyRun(t *testing.T) {
	db := testDatabase(t)
	applyMigrationFixtures(t, db, "", "000013_web_sources.up.sql")
	owner, conversation := uuid.NewString(), uuid.NewString()
	dbExec(t, db, "INSERT INTO users (id, account, password_hash) VALUES (?, 'legacy-run-owner', 'fixture')", owner)
	video := addVideo(t, db, owner)
	version := insertConversationTestVersion(t, db, video, 1)
	dbExec(t, db, "INSERT INTO conversations (id, owner_id, video_id, version_id) VALUES (?, ?, ?, ?)", conversation, owner, video, version)
	run := insertWebSourceTestRun(t, db, owner, conversation, version)
	web := uuid.NewString()
	dbExec(t, db, `INSERT INTO web_sources (run_id, id, url, excerpt, fetched_at)
		VALUES (?, ?, 'https://example.invalid/reference', 'legacy excerpt', UTC_TIMESTAMP(6))`, run, web)
	if err := migrations.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM runs WHERE id = ? AND version_id = ? AND conversation_id = ?", run, version, conversation)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM web_sources WHERE run_id = ? AND id = ?", run, web)
	if _, err := db.Exec(`INSERT INTO runs (id, owner_id, kind, graph_revision, input_snapshot, limits)
		VALUES (?, ?, 'visual_analysis', 'fixture', '{}', '{}')`, uuid.NewString(), owner); err == nil {
		t.Fatal("a run outside a conversation accepted a missing version")
	}
}

func TestPrepareRunIsAtomicAndIdempotentForSingleVideo(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "run-prepare-owner", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "单视频字幕", 70)
	created := request(handler, "POST", "/api/v1/videos/"+video+"/conversations", token, "run", map[string]string{"version_id": source.version})
	wantStatus(t, created, http.StatusCreated)
	id := readResponse[conversations.Conversation](t, created).ID
	repo := conversations.NewRepository(testGORM(t, db))
	input := conversations.PrepareRunInput{
		Question: "请解释字幕", GraphRevision: "fixture", SearchLimits: conversations.RunSearchLimits{MemberLimit: 1, HitsPerMember: 2},
	}

	dbExec(t, db, `CREATE TRIGGER fail_run_replay BEFORE INSERT ON idempotency_records FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'fixture run replay failure'`)
	if run, err := repo.PrepareRun(t.Context(), owner.ID, id, "prepare", input); err == nil || run.ID != "" {
		t.Fatalf("failed replay write left a prepared run: %+v, %v", run, err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM runs")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM conversations WHERE id = ? AND active_run_id IS NULL", id)
	dbExec(t, db, "DROP TRIGGER fail_run_replay")

	type outcome struct {
		run conversations.PreparedRun
		err error
	}
	replies := make(chan outcome, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			run, err := repo.PrepareRun(t.Context(), owner.ID, id, "prepare", input)
			replies <- outcome{run, err}
		}()
	}
	close(start)
	a, b := <-replies, <-replies
	if a.err != nil || b.err != nil || a.run != b.run || a.run.ID == "" {
		t.Fatalf("concurrent replay did not preserve the same run: %+v, %+v", a, b)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM runs WHERE id = ? AND version_id = ?", a.run.ID, source.version)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM conversations WHERE id = ? AND active_run_id = ?", id, a.run.ID)
	if _, err := repo.PrepareRun(t.Context(), owner.ID, id, "another", input); !errors.Is(err, conversations.ErrConversationBusy) {
		t.Fatalf("a second active run was accepted: %v", err)
	}
	input.Question = "改用另一个问题"
	if _, err := repo.PrepareRun(t.Context(), owner.ID, id, "prepare", input); !errors.Is(err, idempotency.ErrConflict) {
		t.Fatalf("changed request replay returned %v", err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM runs")
	base := "/api/v1/runs/" + a.run.ID + "/videos/" + video
	cue := base + "/evidence/transcript/" + source.cue
	wantStatus(t, request(handler, "GET", cue, token, "", nil), http.StatusOK)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
	wantStatus(t, request(handler, "GET", cue, token, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", base+"/frames/"+source.frame+"/image", token, "", nil), http.StatusNotFound)
}
