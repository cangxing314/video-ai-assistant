package apiserver

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/notes"
)

func TestCollectionOverviewAndExportUseOrderedSavedNotes(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "export-owner", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "export-outsider", "password": "fixture password"})
	first, second, pending := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	dbExec(t, db, "UPDATE videos SET title = '甲素材' WHERE id = ?", first)
	dbExec(t, db, "UPDATE videos SET title = '乙素材' WHERE id = ?", second)
	dbExec(t, db, "UPDATE videos SET title = '待处理素材' WHERE id = ?", pending)
	source := seedConversationSource(t, db, files, first, 1, "原字幕", 40)
	doc := seedNote(t, db, source)
	otherSource := seedConversationSource(t, db, files, second, 1, "另一个素材的字幕", 175)
	other := seedNote(t, db, otherSource)
	dbExec(t, db, "UPDATE video_chapter_outlines SET items = ? WHERE version_id = ?",
		fmt.Sprintf(`[{"id":"%s","title":"概要","start_ms":750,"end_ms":1250,"key_points":[{"segment_id":"%s","text":"复习要点"}]}]`, doc.Chapters[0].ID, source.cue), source.version)

	created := request(handler, "POST", "/api/v1/collections", token, "export-collection", map[string]string{"title": "复习合集"})
	wantStatus(t, created, 201)
	collection := readResponse[collections.Collection](t, created)
	base := "/api/v1/collections/" + collection.ID
	for _, video := range []string{pending, second, first} {
		added := request(handler, "PUT", base+"/items/"+video, token, "", nil)
		wantStatus(t, added, 200)
		collection = readResponse[collections.Collection](t, added)
	}
	notePath := "/api/v1/notes/" + doc.ID
	read := request(handler, "GET", notePath, token, "", nil)
	wantStatus(t, read, 200)
	draft := readResponse[notes.Note](t, read)
	edited := strings.Replace(draft.BodyMarkdown, source.text, "人工保存的正文", 1)
	wantStatus(t, request(handler, "PATCH", notePath, token, "", notes.Update{Title: "人工标题", BodyMarkdown: edited, Revision: 1}), 200)

	otherPath := "/api/v1/notes/" + other.ID
	otherDraft := readResponse[notes.Note](t, request(handler, "GET", otherPath, token, "", nil))
	withoutFrame := strings.Replace(otherDraft.BodyMarkdown,
		"- [原帧 00:00]("+otherPath+"/frames/"+otherSource.frame+"/image)\n", "", 1)
	wantStatus(t, request(handler, "PATCH", otherPath, token, "", notes.Update{Title: "纯文字", BodyMarkdown: withoutFrame, Revision: 1}), 200)

	for _, suffix := range []string{"/overview", "/export"} {
		wantStatus(t, request(handler, "GET", base+suffix, "", "", nil), 401)
		wantStatus(t, request(handler, "GET", base+suffix, outsider, "", nil), 404)
	}
	wantStatus(t, request(handler, "GET", notePath+"/export", outsider, "", nil), 404)
	wantStatus(t, request(handler, "GET", notePath+"/export?revision=1", token, "", nil), 409)
	overviewReply := request(handler, "GET", base+"/overview", token, "", nil)
	wantStatus(t, overviewReply, 200)
	overview := readResponse[collections.Overview](t, overviewReply)
	if len(overview.Items) != 3 || overview.Items[0].VideoID != pending || overview.Items[0].NoteID != nil ||
		overview.Items[0].VersionID != nil || overview.Items[1].VideoID != second || overview.Items[2].VideoID != first ||
		overview.Items[2].NoteRevision == nil || *overview.Items[2].NoteRevision != 2 ||
		len(overview.Items[2].Chapters) != 1 || overview.Items[2].Chapters[0].KeyPoints[0].Text != "复习要点" {
		t.Fatalf("unexpected overview %+v", overview)
	}
	export := request(handler, "GET", fmt.Sprintf("%s/export?revision=%d", base, collection.Revision), token, "", nil)
	bundle := unzipNoteExport(t, export)
	prefix := fmt.Sprintf("%03d-%s/", overview.Items[2].Position, first)
	markdown := string(bundle[prefix+"note.md"])
	relative := "assets/" + source.frame + ".jpg"
	manifest := string(bundle["manifest.json"])
	if !strings.Contains(markdown, "# 人工标题") || !strings.Contains(markdown, "人工保存的正文") ||
		!strings.Contains(markdown, "]("+relative+")") ||
		!strings.Contains(markdown, "http://127.0.0.1:8080/?t=750&version="+source.version+"&video="+first) ||
		strings.Contains(markdown, "grant=") || strings.Contains(markdown, "note-chapter:") ||
		!bytes.Equal(bundle[prefix+relative], source.jpeg) {
		t.Fatalf("unexpected exported markdown %q and files %v", markdown, export.Header())
	}
	var directory struct {
		CollectionRevision uint64 `json:"collection_revision"`
		Items              []struct {
			VideoID      string `json:"video_id"`
			NoteRevision uint64 `json:"note_revision"`
			Markdown     string `json:"markdown"`
		} `json:"items"`
	}
	if err := json.Unmarshal(bundle["manifest.json"], &directory); err != nil {
		t.Fatal(err)
	}
	if directory.CollectionRevision != collection.Revision || len(directory.Items) != 3 ||
		directory.Items[0].VideoID != pending || directory.Items[0].Markdown != "" || directory.Items[1].VideoID != second ||
		directory.Items[2].VideoID != first || directory.Items[2].NoteRevision != 2 ||
		!strings.Contains(manifest, source.digest) || strings.Contains(manifest, otherSource.frame) {
		t.Fatalf("wrong frozen membership or images: %s", manifest)
	}
	index := string(bundle["README.md"])
	if !strings.Contains(index, "图文笔记尚未就绪") || !strings.Contains(index, "复习要点") ||
		strings.Index(index, "待处理素材") > strings.Index(index, "乙素材") ||
		strings.Index(index, "乙素材") > strings.Index(index, "甲素材") {
		t.Fatalf("unexpected collection directory: %s", index)
	}
	single := unzipNoteExport(t, request(handler, "GET", notePath+"/export?revision=2", token, "", nil))
	if string(single["note.md"]) != markdown || !bytes.Equal(single[relative], source.jpeg) {
		t.Fatal("single-note export differs from the selected collection revision")
	}
	frozenNoteRepo := notes.New(testGORM(t, db), nil, nil)
	frozen, err := frozenNoteRepo.SnapshotExport(t.Context(), owner.ID, collection.ID, "", collection.Revision)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, request(handler, "PATCH", notePath, token, "", notes.Update{Title: "之后的修订", BodyMarkdown: edited, Revision: 2}), 200)
	if err := frozenNoteRepo.CheckExportAccess(t.Context(), owner.ID, frozen); err != nil || frozen.Notes[1].Revision != 2 {
		t.Fatalf("new edit invalidated or modified the pinned draft: %+v, %v", frozen.Notes, err)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", first)
	if err := frozenNoteRepo.CheckExportAccess(t.Context(), owner.ID, frozen); !errors.Is(err, collections.ErrNotFound) {
		t.Fatalf("deleted member was still eligible for the prepared ZIP: %v", err)
	}
	wantStatus(t, request(handler, "GET", notePath+"/export", token, "", nil), 404)
	wantStatus(t, request(handler, "DELETE", base+"/items/"+second, token, "", nil), 204)
	wantStatus(t, request(handler, "GET", fmt.Sprintf("%s/export?revision=%d", base, collection.Revision), token, "", nil), 409)
}

func unzipNoteExport(t *testing.T, response *httptest.ResponseRecorder) map[string][]byte {
	t.Helper()
	wantStatus(t, response, 200)
	if response.Header().Get("Content-Type") != "application/zip" ||
		response.Header().Get("Cache-Control") != "private, no-store" ||
		!strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment; filename=") {
		t.Fatalf("unexpected ZIP response headers: %v", response.Header())
	}
	archive, err := zip.NewReader(bytes.NewReader(response.Body.Bytes()), int64(response.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	entries := make(map[string][]byte)
	for _, item := range archive.File {
		contents, err := item.Open()
		if err != nil {
			t.Fatal(err)
		}
		value, err := io.ReadAll(contents)
		contents.Close()
		if err != nil {
			t.Fatal(err)
		}
		if _, duplicate := entries[item.Name]; duplicate {
			t.Fatalf("duplicate archive entry %s", item.Name)
		}
		entries[item.Name] = value
	}
	return entries
}
