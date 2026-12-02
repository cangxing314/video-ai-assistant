package apiserver

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/notes"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
)

func seedNote(t *testing.T, db *sql.DB, source conversationSource) tasks.NoteDocument {
	t.Helper()
	start, end, frame := int64(750), int64(1250), int64(875321)
	citation := tasks.NoteEvidence{ID: source.cue, Modality: "transcript", StartMS: &start, EndMS: &end}
	document := tasks.NoteDocument{ID: uuid.NewString(), VersionID: source.version, Title: "生成笔记", Generator: tasks.NoteGenerator, Revision: 1,
		Chapters: []tasks.NoteChapter{
			{ID: uuid.NewString(), Title: "开篇", Blocks: []tasks.NoteBlock{
				{ID: uuid.NewString(), Kind: "excerpt", Text: source.text, Evidence: citation},
				{ID: uuid.NewString(), Kind: "image", Evidence: tasks.NoteEvidence{ID: source.frame, Modality: "frame", TimestampUS: &frame}},
			}},
			{ID: uuid.NewString(), Title: "末章", Blocks: []tasks.NoteBlock{
				{ID: uuid.NewString(), Kind: "excerpt", Text: "另一章的原文", Evidence: citation},
			}},
		},
	}
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "INSERT INTO video_chapter_outlines (version_id, generator, items) VALUES (?, 'fixture', '[]')", source.version)
	dbExec(t, db, "INSERT INTO video_chapter_selections (version_id, generator, items) VALUES (?, 'fixture', '[]')", source.version)
	dbExec(t, db, "INSERT INTO video_illustrated_notes (id, version_id, document) VALUES (?, ?, ?)", document.ID, source.version, string(body))
	return document
}

func TestNoteDraftRevisionAndChapterProposalAreIsolated(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "notes-owner", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "notes-outsider", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "第一章原始字幕", 40)
	document := seedNote(t, db, source)
	path := "/api/v1/notes/" + document.ID

	wantStatus(t, request(handler, "GET", path, outsider, "", nil), 404)
	read := request(handler, "GET", path, token, "", nil)
	wantStatus(t, read, 200)
	note := readResponse[notes.Note](t, read)
	if note.Revision != 1 || note.ID != document.ID || note.VersionID != source.version || len(note.Chapters) != 2 ||
		!strings.Contains(note.BodyMarkdown, source.text) || !strings.Contains(note.BodyMarkdown, source.frame) {
		t.Fatalf("invalid editable baseline: %+v", note)
	}
	newBody := strings.Replace(note.BodyMarkdown, source.text, "人工改了开篇", 1)
	newBody = strings.Replace(newBody, "另一章的原文", "人工保留的末章 😀", 1)
	saved := request(handler, "PATCH", path, token, "", notes.Update{Title: "人工标题", BodyMarkdown: newBody, Revision: 1})
	wantStatus(t, saved, 200)
	newDraft := readResponse[notes.Note](t, saved)
	if newDraft.Title != "人工标题" || newDraft.Revision != 2 || newDraft.BodyMarkdown != newBody {
		t.Fatalf("manual edits not saved: %+v", newDraft)
	}
	stale := request(handler, "PATCH", path, token, "", notes.Update{Title: "另一标签页", BodyMarkdown: note.BodyMarkdown, Revision: 1})
	wantStatus(t, stale, 409)
	wantCode(t, stale, "REVISION_CONFLICT")
	wantStatus(t, request(handler, "PATCH", path, token, "", notes.Update{Title: "破坏章节", BodyMarkdown: "删除章节边界", Revision: 2}), 400)

	input := notes.ProposalInput{Kind: "regenerate_chapter", ChapterID: document.Chapters[0].ID, Revision: 2}
	created := request(handler, "POST", path+"/proposals", token, "chapter-proposal", input)
	wantStatus(t, created, 201)
	proposal := readResponse[notes.Proposal](t, created)
	if proposal.Status != "ready" || proposal.BaseRevision != 2 || proposal.SourceType != "source_grounded" ||
		!strings.Contains(proposal.ReplacementMarkdown, source.text) || strings.Contains(proposal.ReplacementMarkdown, "另一章") {
		t.Fatalf("invalid chapter preview: %+v", proposal)
	}
	previewPath := path + "/proposals/" + proposal.ID
	wantStatus(t, request(handler, "GET", previewPath, outsider, "", nil), 404)
	stillSaved := readResponse[notes.Note](t, request(handler, "GET", path, token, "", nil))
	if stillSaved.Revision != 2 || stillSaved.BodyMarkdown != newBody {
		t.Fatalf("proposal generation modified the draft: %+v", stillSaved)
	}
	applied := request(handler, "POST", previewPath+"/apply", token, "", map[string]int{"revision": 2})
	wantStatus(t, applied, 200)
	done := readResponse[notes.Note](t, applied)
	if done.Revision != 3 || done.Title != newDraft.Title || done.Chapters[0].BodyMarkdown != note.Chapters[0].BodyMarkdown ||
		done.Chapters[1].BodyMarkdown != newDraft.Chapters[1].BodyMarkdown {
		t.Fatalf("chapter application changed unrelated content: %+v", done)
	}
	replay := request(handler, "POST", path+"/proposals", token, "chapter-proposal", input)
	wantStatus(t, replay, 201)
	if got := readResponse[notes.Proposal](t, replay); got.ID != proposal.ID || got.Status != "applied" {
		t.Fatalf("replay generated another proposal: %+v", got)
	}
	wantStatus(t, request(handler, "POST", previewPath+"/apply", token, "", map[string]int{"revision": 2}), 200)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM notes WHERE id = ? AND revision = 3", document.ID)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM video_illustrated_notes WHERE id = ? AND document->>'$.revision' = '1'", document.ID)
}

func TestNoteRewriteRetainsStalePreviewAndMetersModel(t *testing.T) {
	db, files, public := ingestFixture(t)
	owner, token := registerAndLogin(t, public, map[string]string{"account": "note-rewrite-owner", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "章节绑定的原字幕", 40)
	doc := seedNote(t, db, source)

	entered, release := make(chan struct{}, 2), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), source.text) || strings.Contains(string(body), "另一章的原文") ||
			r.Header.Get("X-Client-Request-Id") == "" {
			t.Errorf("unexpected or unmetered note request: %v", err)
		}
		entered <- struct{}{}
		select {
		case <-release:
			_, _ = io.WriteString(w, `{"model":"fixture","usage":{"total_tokens":47},"choices":[{"finish_reason":"stop","message":{"content":"改写后的结论"}}]}`)
		case <-r.Context().Done():
		}
	}))
	defer provider.Close()
	model, err := summary.NewClient(provider.URL, "", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	handler := testHandlerWithPlanner(t, db, io.Discard, files, model)
	path := "/api/v1/notes/" + doc.ID
	startRead := request(handler, "GET", path, token, "", nil)
	wantStatus(t, startRead, 200)
	base := readResponse[notes.Note](t, startRead)
	body := strings.Replace(base.BodyMarkdown, "## 开篇\n\n", "## 开篇\n\n😀 保留 旧段落 后文\n\n", 1)
	save := request(handler, "PATCH", path, token, "", notes.Update{Title: base.Title, Revision: 1, BodyMarkdown: body})
	wantStatus(t, save, 200)
	first := readResponse[notes.Note](t, save)
	offset := strings.Index(first.Chapters[0].BodyMarkdown, "旧段落")
	left := utf8.RuneCountInString(first.Chapters[0].BodyMarkdown[:offset])
	right := left + 3
	input := notes.ProposalInput{Kind: "rewrite_selection", ChapterID: doc.Chapters[0].ID, Revision: 2, StartOffset: &left, EndOffset: &right}
	missing := request(public, "POST", path+"/proposals", token, "without-model", input)
	wantStatus(t, missing, 503)
	wantCode(t, missing, "NOTE_MODEL_UNAVAILABLE")
	results := make(chan *httptest.ResponseRecorder, 1)
	go func() { results <- request(handler, "POST", path+"/proposals", token, "rewrite-before-edit", input) }()
	awaitChat(t, entered)
	changed := request(handler, "PATCH", path, token, "", notes.Update{Title: "编辑期间的新标题", Revision: 2, BodyMarkdown: body})
	wantStatus(t, changed, 200)
	close(release)
	var preview *httptest.ResponseRecorder
	select {
	case preview = <-results:
	case <-time.After(5 * time.Second):
		t.Fatal("preview did not return")
	}
	wantStatus(t, preview, 201)
	firstPreview := readResponse[notes.Proposal](t, preview)
	if firstPreview.Status != "ready" || firstPreview.OriginalMarkdown != "旧段落" || firstPreview.SourceType != "supplementary_explanation" {
		t.Fatalf("selection identity was lost: %+v", firstPreview)
	}
	stale := request(handler, "POST", path+"/proposals/"+firstPreview.ID+"/apply", token, "", map[string]int{"revision": 2})
	wantStatus(t, stale, 409)
	wantCode(t, stale, "REVISION_CONFLICT")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM note_proposals WHERE id = ? AND status = 'ready'", firstPreview.ID)

	input.Revision = 3
	ready := request(handler, "POST", path+"/proposals", token, "rewrite-current", input)
	wantStatus(t, ready, 201)
	target := readResponse[notes.Proposal](t, ready)
	applied := request(handler, "POST", path+"/proposals/"+target.ID+"/apply", token, "", map[string]int{"revision": 3})
	wantStatus(t, applied, 200)
	view := readResponse[notes.Note](t, applied)
	if view.Revision != 4 || view.Title != "编辑期间的新标题" || !strings.Contains(view.BodyMarkdown, "😀 保留 **模型改写** 改写后的结论 后文") ||
		!strings.Contains(view.BodyMarkdown, source.frame) || view.Chapters[1].BodyMarkdown != base.Chapters[1].BodyMarkdown {
		t.Fatalf("rewrite modified non-selected content: %+v", view)
	}
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM model_call_reservations WHERE run_id IN (?, ?) AND actual_tokens = 47 AND status = 'settled'",
		firstPreview.ID, target.ID)
}

func TestNoteAnswerAttachmentKeepsSourceTypesAndPinnedAuthorization(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "note-answer-owner", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "note-answer-other", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "已核验的原字幕", 40)
	doc := seedNote(t, db, source)
	replacement := seedNote(t, db, seedConversationSource(t, db, files, video, 2, "另一版本", 175))
	build := insertSearchableTestTranscriptBuild(t, db, owner.ID, source.version, source.cue)
	dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", source.version, build)
	repo := conversations.NewRepository(testGORM(t, db))
	conversation, err := repo.CreateVideo(t.Context(), owner.ID, video, source.version, "capture-conversation")
	if err != nil {
		t.Fatal(err)
	}
	run, err := repo.PrepareRun(t.Context(), owner.ID, conversation.ID, "capture-note-answer", conversations.PrepareRunInput{
		Question: "原视频和网页怎么解释？", GraphRevision: agentservice.TextFactAnswerRevision, WebEnabled: true,
		SearchLimits: conversations.RunSearchLimits{MemberLimit: 1, HitsPerMember: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/notes/" + doc.ID
	attach := path + "/answers/" + run.ID
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", replacement.VersionID, video)
	evidencePath := path + "/evidence/transcript/" + source.cue
	wantStatus(t, request(handler, "GET", evidencePath, token, "", nil), 200)
	wantStatus(t, request(handler, "GET", evidencePath, outsider, "", nil), 404)
	frame := request(handler, "GET", path+"/frames/"+source.frame+"/image", token, "", nil)
	wantStatus(t, frame, 200)
	if !strings.EqualFold(frame.Header().Get("Content-Type"), "image/jpeg") || frame.Body.String() != string(source.jpeg) {
		t.Fatal("pinned note returned the wrong original JPEG")
	}
	wantStatus(t, request(handler, "GET", "/api/v1/notes/"+replacement.ID+"/frames/"+source.frame+"/image", token, "", nil), 404)
	wantStatus(t, request(handler, "PUT", attach, token, "", map[string]int{"revision": 1}), 404)
	start, end, fetched := int64(750), int64(1250), time.Now().UTC().Truncate(time.Microsecond)
	web := agentservice.WebSource{Kind: "web", RunID: run.ID, SourceID: uuid.NewString(), URL: "https://example.org/guide",
		Title: "外部网页", Excerpt: "网页证据的独立片段。", FetchedAt: fetched}
	result := agentservice.TextFactResult{RunID: run.ID, GraphRevision: run.GraphRevision, ExecutionEpoch: 1, Status: "evidence_found",
		Coverage: agentservice.TextFactCoverage{ConversationID: conversation.ID,
			Members: []agentservice.TextFactMember{{VideoID: video, VideoTitle: "fixture", VersionID: &source.version, Position: 1, Status: "searched", HitCount: 1}}},
		Evidence: []agentservice.TranscriptCitation{{Kind: "transcript", VideoID: video, VideoTitle: "fixture", VersionID: source.version,
			EvidenceID: source.cue, StartMS: &start, EndMS: &end, Text: source.text,
			EvidenceURL: "/api/v1/runs/" + run.ID + "/videos/" + video + "/evidence/transcript/" + source.cue}},
		Answer: &agentservice.TextFactAnswer{Kind: "extractive", Message: "原字幕回答", Excerpts: []agentservice.AnswerExcerpt{
			{SourceType: "source_grounded", EvidenceID: source.cue, Text: source.text}}},
		Additions: &agentservice.AnswerAdditions{WebStatus: "completed", WebSources: []agentservice.WebSource{web},
			SupplementStatus: "completed", Supplement: "模型的一般性补充。"},
	}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "UPDATE runs SET execution_epoch = 1, status = 'succeeded' WHERE id = ?", run.ID)
	dbExec(t, db, "INSERT INTO run_attempts (run_id, execution_epoch, graph_revision, status) VALUES (?, 1, ?, 'succeeded')", run.ID, run.GraphRevision)
	dbExec(t, db, "INSERT INTO run_web_searches (run_id, execution_epoch, query, status) VALUES (?, 1, 'fixture', 'completed')", run.ID)
	dbExec(t, db, "INSERT INTO web_sources (run_id, id, url, title, excerpt, fetched_at, execution_epoch) VALUES (?, ?, ?, ?, ?, ?, 1)",
		run.ID, web.SourceID, web.URL, web.Title, web.Excerpt, fetched)
	dbExec(t, db, "INSERT INTO generated_outputs (id, run_id, kind, body) VALUES (?, ?, 'chat_answer', ?)", uuid.NewString(), run.ID, string(body))
	wantStatus(t, request(handler, "PUT", attach, outsider, "", map[string]int{"revision": 1}), 404)
	wantStatus(t, request(handler, "PUT", "/api/v1/notes/"+replacement.ID+"/answers/"+run.ID, token, "", map[string]int{"revision": 1}), 404)
	for range 2 {
		inserted := request(handler, "PUT", attach, token, "", map[string]int{"revision": 1})
		wantStatus(t, inserted, 200)
		note := readResponse[notes.Note](t, inserted)
		if note.Revision != 2 || len(note.Answers) != 1 || note.Answers[0].Question != "原视频和网页怎么解释？" ||
			note.Answers[0].Answer.Answer.Excerpts[0].SourceType != "source_grounded" ||
			note.Answers[0].Answer.Evidence[0].EvidenceURL != result.Evidence[0].EvidenceURL ||
			note.Answers[0].Answer.Additions.WebSources[0].SourceID != web.SourceID ||
			note.Answers[0].Answer.Additions.Supplement != result.Additions.Supplement {
			t.Fatalf("unfaithful answer attachment: %+v", note)
		}
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM note_answer_attachments WHERE note_id = ?", doc.ID)
	exported := unzipNoteExport(t, request(handler, "GET", path+"/export?revision=2", token, "", nil))
	markdown := string(exported["note.md"])
	for _, expected := range []string{"原视频和网页怎么解释？", "视频依据", "模型补充", "网页依据", web.URL, source.version} {
		if !strings.Contains(markdown, expected) {
			t.Fatalf("missing exported answer content %q in %q", expected, markdown)
		}
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
	wantStatus(t, request(handler, "GET", path, token, "", nil), 404)
}
