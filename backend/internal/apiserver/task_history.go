package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
)

func historyPage(c *gin.Context) (string, int, bool) {
	limit, ok := pageLimit(c)
	if !ok {
		return "", 0, false
	}
	before, ok := optionalID(c, "cursor")
	return before, limit, ok
}

func optionalID(c *gin.Context, name string) (string, bool) {
	value, present := c.GetQuery(name)
	if !present {
		return "", true
	}
	return validateID(c, name, value)
}

func (s *server) listTaskHistory(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	before, limit, ok := historyPage(c)
	if !ok {
		return
	}
	version, ok := optionalID(c, "version_id")
	if !ok {
		return
	}
	batch, ok := optionalID(c, "batch_id")
	if !ok {
		return
	}
	status := c.Query("status")
	switch status {
	case "", "queued", "running", "retry_wait", "failed", "succeeded", "cancel_requested", "cancelled":
	default:
		invalid(c, "invalid task status")
		return
	}
	result, err := s.tasks.List(c.Request.Context(), c.GetString(ownerIDKey), tasks.HistoryFilter{
		Version: version, Batch: batch, Status: status, Before: before, Limit: limit,
	})
	s.noteResponse(c, http.StatusOK, result, err)
}

func (s *server) listTaskAttempts(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if task, ok := pathID(c, "task_id"); ok {
		result, err := s.tasks.Attempts(c.Request.Context(), c.GetString(ownerIDKey), task)
		s.noteResponse(c, http.StatusOK, gin.H{"items": result}, err)
	}
}

func (s *server) listImportBatches(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if before, limit, ok := historyPage(c); ok {
		result, err := s.ingest.ListBatches(c.Request.Context(), c.GetString(ownerIDKey), before, limit)
		s.noteResponse(c, http.StatusOK, result, err)
	}
}

func (s *server) listLinkImports(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if before, limit, ok := historyPage(c); ok {
		result, err := s.ingest.ListLinkImports(c.Request.Context(), c.GetString(ownerIDKey), before, limit)
		s.noteResponse(c, http.StatusOK, result, err)
	}
}

func (s *server) importVideoLink(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var input ingest.LinkImportInput
	if decodeJSON(c, &input) {
		result, err := s.ingest.ImportVideoLink(c.Request.Context(), c.GetString(ownerIDKey), c.GetHeader("Idempotency-Key"), input)
		s.noteResponse(c, http.StatusAccepted, result, err)
	}
}
