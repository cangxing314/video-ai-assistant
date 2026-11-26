package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *server) getTask(c *gin.Context) {
	id, ok := pathID(c, "task_id")
	if !ok {
		return
	}
	task, err := s.tasks.Get(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, task)
}

func (s *server) cancelTask(c *gin.Context) {
	id, ok := pathID(c, "task_id")
	if !ok {
		return
	}
	task, err := s.tasks.Cancel(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, task)
}

func (s *server) retryTask(c *gin.Context) {
	id, ok := pathID(c, "task_id")
	if !ok {
		return
	}
	task, err := s.tasks.Retry(c.Request.Context(), c.GetString(ownerIDKey), id, c.GetHeader("Idempotency-Key"))
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, task)
}

func (s *server) cancelBatch(c *gin.Context) {
	s.cancelImport(c, "")
}

func (s *server) cancelImportItem(c *gin.Context) {
	id, ok := pathID(c, "item_id")
	if ok {
		s.cancelImport(c, id)
	}
}

func (s *server) cancelImport(c *gin.Context, item string) {
	batch, ok := pathID(c, "batch_id")
	if !ok {
		return
	}
	ctx, owner := c.Request.Context(), c.GetString(ownerIDKey)
	if err := s.tasks.CancelImport(ctx, owner, batch, item); err != nil {
		s.serviceError(c, err)
		return
	}
	view, err := s.ingest.GetBatch(ctx, owner, batch)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	if item != "" {
		for _, entry := range view.Items {
			if entry.ID == item {
				c.JSON(http.StatusAccepted, entry)
				return
			}
		}
		problem(c, http.StatusNotFound, "NOT_FOUND", "resource not found", nil)
		return
	}
	c.JSON(http.StatusAccepted, view)
}
