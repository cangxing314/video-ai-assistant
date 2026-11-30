package apiserver

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
)

func TestPrepareIndexInputFromStoredTranscript(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "index-owner", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "index-other", "password": "fixture password"})
	_, delivery := queuedSource(t, db, handler, token, srtA+"\n3\n00:00:03,000 --> 00:00:04,000\nText A\n")
	var versionID string
	if err := db.QueryRow("SELECT version_id FROM processing_tasks WHERE id = ?", delivery.TaskID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	if _, err := indexing.PrepareTranscript(t.Context(), db, owner.ID, versionID); !errors.Is(err, indexing.ErrNoTranscript) {
		t.Fatalf("before the worker finishes, expected no transcript, got %v", err)
	}

	repo := tasks.NewRepository(testGORM(t, db))
	worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle, nil)
	payload, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, payload)); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'visual', 0, 0, 1000, 'visual fixture')`, uuid.NewString(), versionID)

	input, err := indexing.PrepareTranscript(t.Context(), db, owner.ID, versionID)
	if err != nil {
		t.Fatal(err)
	}
	if input.OwnerID != owner.ID || input.VersionID != versionID || input.Modality != "transcript" || input.Dimension != 4 || len(input.Segments) != 2 {
		t.Fatalf("unexpected index input: %+v", input)
	}
	for i, segment := range input.Segments {
		var storedID string
		if err := db.QueryRow("SELECT id FROM segments WHERE version_id = ? AND modality = 'transcript' AND ordinal = ?", versionID, i).Scan(&storedID); err != nil {
			t.Fatal(err)
		}
		if segment.Ordinal != uint32(i) || segment.SegmentID != storedID {
			t.Fatalf("segment %d should use stored ID %s, got %+v", i, storedID, segment)
		}
	}
	if input.Segments[0].Vector != input.Segments[1].Vector {
		t.Fatal("identical subtitle text should produce identical vectors")
	}
	if again, err := indexing.PrepareTranscript(t.Context(), db, owner.ID, versionID); err != nil || !slices.Equal(input.Segments, again.Segments) {
		t.Fatalf("repeated preview should produce the same segments: %+v, %v", again, err)
	}
	if _, err := indexing.PrepareTranscript(t.Context(), db, other.ID, versionID); !errors.Is(err, indexing.ErrNoTranscript) {
		t.Fatalf("the other owner should see no transcript, got %v", err)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE owner_id = ?", owner.ID)
	if _, err := indexing.PrepareTranscript(t.Context(), db, owner.ID, versionID); !errors.Is(err, indexing.ErrNoTranscript) {
		t.Fatalf("deleted material should yield no transcript, got %v", err)
	}
}
