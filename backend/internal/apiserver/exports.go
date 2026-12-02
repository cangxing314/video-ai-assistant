package apiserver

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"

	"github.com/gin-gonic/gin"

	"videoassistant/backend/internal/notes"
)

func (s *server) collectionOverview(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if id, ok := pathID(c, "collection_id"); ok {
		result, err := s.collections.Overview(c.Request.Context(), c.GetString(ownerIDKey), id)
		s.noteResponse(c, http.StatusOK, result, err)
	}
}

func (s *server) exportCollection(c *gin.Context) {
	if id, ok := pathID(c, "collection_id"); ok {
		s.exportArchive(c, id, "", "collection-"+id+".zip")
	}
}

func (s *server) exportNote(c *gin.Context) {
	if id, ok := pathID(c, "note_id"); ok {
		s.exportArchive(c, "", id, "note-"+id+".zip")
	}
}

func (s *server) exportArchive(c *gin.Context, collectionID, noteID, filename string) {
	c.Header("Cache-Control", "private, no-store")
	var revision uint64
	if value, exists := c.GetQuery("revision"); exists {
		parsed, err := strconv.ParseUint(value, 10, 64)
		if err != nil || parsed == 0 {
			invalid(c, "revision must be a positive integer")
			return
		}
		revision = parsed
	}
	select {
	case s.exportSlots <- struct{}{}:
		defer func() { <-s.exportSlots }()
	default:
		problem(c, http.StatusServiceUnavailable, "EXPORT_BUSY", "try the export again after another export finishes", nil)
		return
	}
	ctx, owner := c.Request.Context(), c.GetString(ownerIDKey)
	snapshot, err := s.notes.SnapshotExport(ctx, owner, collectionID, noteID, revision)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	archive, err := os.CreateTemp("", "video-note-export-*.zip")
	if err != nil {
		s.serviceError(c, err)
		return
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	openFrame := func(ctx context.Context, source notes.ExportFrame) (io.ReadCloser, string, error) {
		if source.RunID != "" {
			return s.ingest.OpenRunFrame(ctx, owner, source.RunID, source.VideoID, source.FrameID)
		}
		return s.ingest.OpenNoteFrame(ctx, owner, source.NoteID, source.FrameID)
	}
	if err := notes.WriteExport(ctx, archive, s.ingest.WorkspaceOrigin(), snapshot, openFrame); err != nil {
		if errors.Is(err, notes.ErrExportTooLarge) {
			problem(c, http.StatusRequestEntityTooLarge, "EXPORT_TOO_LARGE", err.Error(), nil)
			return
		}
		s.serviceError(c, err)
		return
	}
	length, err := archive.Seek(0, io.SeekCurrent)
	if err == nil {
		_, err = archive.Seek(0, io.SeekStart)
	}
	if err == nil {
		err = s.notes.CheckExportAccess(ctx, owner, snapshot)
	}
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", "attachment; filename="+filename)
	c.Header("Content-Length", strconv.FormatInt(length, 10))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, archive)
}
