package apiserver

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
)

func TestTranscriptPagesStayInTheCurrentOwnedVersion(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "transcript-page-owner", "password": "fixture password"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "transcript-page-other", "password": "fixture password"})
	const source = "1\n00:00:00,125 --> 00:00:01,000\n第一段\n\n" +
		"2\n00:00:01,250 --> 00:00:02,000\n第二段\n\n" +
		"3\n00:00:02,500 --> 00:00:03,000\n第三段\n"
	_, delivery := queuedSource(t, db, handler, token, source)
	repo := tasks.NewRepository(testGORM(t, db))
	attempt := claim(t, repo, delivery)
	var video string
	if err := db.QueryRow("SELECT video_id FROM video_versions WHERE id = ?", attempt.VersionID).Scan(&video); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/videos/" + video + "/transcript"
	get := func(query string) ingest.TranscriptPage {
		t.Helper()
		reply := request(handler, "GET", path+query, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		if reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("transcript response should not be cached")
		}
		return readResponse[ingest.TranscriptPage](t, reply)
	}
	if before := get(""); before.VersionID != attempt.VersionID || before.Items == nil || len(before.Items) != 0 || before.NextCursor != nil {
		t.Fatalf("expected a versioned empty page during preparation, got %+v", before)
	}
	wantStatus(t, request(handler, "GET", path, "", "", nil), http.StatusUnauthorized)
	wantStatus(t, request(handler, "GET", path, other, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", path+"?limit=101", token, "", nil), http.StatusBadRequest)
	if err := repo.Finish(t.Context(), *attempt, ingest.InspectSRT(strings.NewReader(source))); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, `INSERT INTO segments (id,version_id,modality,ordinal,start_ms,end_ms,content)
		VALUES (?,?,'visual',0,0,1000,'excluded')`, uuid.NewString(), attempt.VersionID)

	first := get("?limit=1")
	if first.VersionID != attempt.VersionID || first.NextCursor == nil || len(first.Items) != 1 ||
		first.Items[0].Ordinal != 0 || first.Items[0].StartMS != 125 || first.Items[0].EndMS != 1000 || first.Items[0].Text != "第一段" ||
		uuid.Validate(first.Items[0].ID) != nil {
		t.Fatalf("unexpected first page %+v", first)
	}
	cursor := url.QueryEscape(*first.NextCursor)
	second := get("?limit=2&cursor=" + cursor)
	if second.VersionID != first.VersionID || second.NextCursor != nil || len(second.Items) != 2 ||
		second.Items[0].Ordinal != 1 || second.Items[0].Text != "第二段" || second.Items[1].Ordinal != 2 ||
		second.Items[1].StartMS != 2500 || second.Items[1].EndMS != 3000 {
		t.Fatalf("unexpected last page %+v", second)
	}
	if all := get(""); !slices.Equal(all.Items, append(first.Items, second.Items...)) || all.NextCursor != nil {
		t.Fatalf("paged and whole views differ: %+v", all)
	}

	wantStatus(t, request(handler, "GET", path+"?cursor="+cursor+"x", token, "", nil), http.StatusBadRequest)
	wantStatus(t, request(handler, "GET", path+"?cursor="+cursor, other, "", nil), http.StatusBadRequest)
	otherVideo := addVideo(t, db, owner.ID)
	wantStatus(t, request(handler, "GET", "/api/v1/videos/"+otherVideo+"/transcript?cursor="+cursor, token, "", nil), http.StatusBadRequest)

	newVersion := uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id,video_id,revision,content_sha256,processing_config)
		VALUES (?,?,2,REPEAT('1',64),'{}')`, newVersion, video)
	dbExec(t, db, `INSERT INTO segments (id,version_id,modality,ordinal,start_ms,end_ms,content)
		VALUES (?,?,'transcript',0,0,1000,'新版本')`, uuid.NewString(), newVersion)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", newVersion, video)
	reply := request(handler, "GET", path+"?cursor="+cursor, token, "", nil)
	wantStatus(t, reply, http.StatusConflict)
	wantCode(t, reply, "VERSION_CHANGED")
	if current := get(""); current.VersionID != newVersion || len(current.Items) != 1 || current.Items[0].Text != "新版本" {
		t.Fatalf("expected the new active version, got %+v", current)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
	wantStatus(t, request(handler, "GET", path, token, "", nil), http.StatusNotFound)
}

func TestTranscriptKeywordSearchPreservesOrderAndTimeRanges(t *testing.T) {
	db, _, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "transcript-keyword-owner", "password": "fixture password"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "transcript-keyword-other", "password": "fixture password"})
	const source = "1\n00:00:00,125 --> 00:00:01,000\n预习 SQL，示例 A_B，折扣 50%。\n\n" +
		"2\n00:00:01,250 --> 00:00:02,000\n复习索引，示例 AxB，折扣 50 元。\n\n" +
		"3\n00:00:02,500 --> 00:00:03,000\n课后预习 sql。\n\n" +
		"4\n00:00:03,500 --> 00:00:04,000\nCafé 的发音。\n\n" +
		"5\n00:00:04,500 --> 00:00:05,000\nCafe 的含义。\n"
	_, delivery := queuedSource(t, db, handler, token, source)
	repo := tasks.NewRepository(testGORM(t, db))
	attempt := claim(t, repo, delivery)
	if err := repo.Finish(t.Context(), *attempt, ingest.InspectSRT(strings.NewReader(source))); err != nil {
		t.Fatal(err)
	}
	var video string
	if err := db.QueryRow("SELECT video_id FROM video_versions WHERE id = ?", attempt.VersionID).Scan(&video); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, `INSERT INTO segments (id,version_id,modality,ordinal,start_ms,end_ms,content)
		VALUES (?,?,'visual',0,0,1000,'预习 SQL')`, uuid.NewString(), attempt.VersionID)
	path := "/api/v1/videos/" + video + "/transcript"
	search := func(options url.Values) ingest.TranscriptPage {
		t.Helper()
		reply := request(handler, "GET", path+"?"+options.Encode(), token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		return readResponse[ingest.TranscriptPage](t, reply)
	}

	first := search(url.Values{"q": {"预习"}, "limit": {"1"}})
	if first.VersionID != attempt.VersionID || first.NextCursor == nil || len(first.Items) != 1 ||
		first.Items[0].Ordinal != 0 || first.Items[0].StartMS != 125 || first.Items[0].EndMS != 1000 {
		t.Fatalf("unexpected first search page %+v", first)
	}
	second := search(url.Values{"q": {" 预习 "}, "cursor": {*first.NextCursor}, "limit": {"1"}})
	if second.VersionID != first.VersionID || second.NextCursor != nil || len(second.Items) != 1 ||
		second.Items[0].Ordinal != 2 || second.Items[0].Text != "课后预习 sql。" ||
		second.Items[0].StartMS != 2500 || second.Items[0].EndMS != 3000 {
		t.Fatalf("unexpected second search page %+v", second)
	}
	tests := []struct {
		q        string
		ordinals []uint32
	}{
		{"SQL", []uint32{0, 2}},
		{"A_B", []uint32{0}},
		{"50%", []uint32{0}},
		{"CAFÉ", []uint32{3}},
		{"不存在", []uint32{}},
		{"  ", []uint32{0, 1, 2, 3, 4}},
	}
	for _, test := range tests {
		result := search(url.Values{"q": {test.q}})
		ordinals := make([]uint32, 0, len(result.Items))
		for _, item := range result.Items {
			ordinals = append(ordinals, item.Ordinal)
		}
		if !slices.Equal(ordinals, test.ordinals) || result.NextCursor != nil || result.Items == nil {
			t.Errorf("q=%q returned %+v, want ordinals %v", test.q, result, test.ordinals)
		}
	}

	cursor := url.QueryEscape(*first.NextCursor)
	wantStatus(t, request(handler, "GET", path+"?q="+url.QueryEscape("复习")+"&cursor="+cursor, token, "", nil), http.StatusBadRequest)
	wantStatus(t, request(handler, "GET", path+"?cursor="+cursor, token, "", nil), http.StatusBadRequest)
	wantStatus(t, request(handler, "GET", path+"?q="+url.QueryEscape(strings.Repeat("字", 121)), token, "", nil), http.StatusBadRequest)
	wantStatus(t, request(handler, "GET", path+"?q=%FF", token, "", nil), http.StatusBadRequest)
	wantStatus(t, request(handler, "GET", path+"?q="+url.QueryEscape("预习"), other, "", nil), http.StatusNotFound)
}
