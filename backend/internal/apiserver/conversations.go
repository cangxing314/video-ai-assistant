package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *server) createVideoConversation(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	var input struct {
		VersionID string `json:"version_id"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	version, ok := validateID(c, "version_id", input.VersionID)
	if !ok {
		return
	}
	result, err := s.conversations.CreateVideo(c.Request.Context(), c.GetString(ownerIDKey), video, version, c.GetHeader("Idempotency-Key"))
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, result)
}

func (s *server) getConversation(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "conversation_id")
	if !ok {
		return
	}
	result, err := s.conversations.Get(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
