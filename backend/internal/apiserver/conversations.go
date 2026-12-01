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

func (s *server) createCollectionConversation(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	collection, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	var input struct {
		Revision uint64 `json:"revision"`
	}
	if !decodeJSON(c, &input) || !requireRevision(c, input.Revision) {
		return
	}
	result, err := s.conversations.CreateCollection(c.Request.Context(), c.GetString(ownerIDKey), collection, input.Revision, c.GetHeader("Idempotency-Key"))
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

func (s *server) getConversationEvidence(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	conversation, ok := pathID(c, "conversation_id")
	if !ok {
		return
	}
	id, ok := pathID(c, "evidence_id")
	if !ok {
		return
	}
	result, err := s.ingest.GetConversationEvidence(c.Request.Context(), c.GetString(ownerIDKey), conversation, c.Param("kind"), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) conversationFrameImage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	conversation, ok := pathID(c, "conversation_id")
	if !ok {
		return
	}
	frame, ok := pathID(c, "frame_id")
	if !ok {
		return
	}
	file, digest, err := s.ingest.OpenConversationFrame(c.Request.Context(), c.GetString(ownerIDKey), conversation, frame)
	s.serveFrameImage(c, file, digest, err)
}

func (s *server) getCollectionConversationEvidence(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	conversation, ok := pathID(c, "conversation_id")
	if !ok {
		return
	}
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	id, ok := pathID(c, "evidence_id")
	if !ok {
		return
	}
	result, err := s.ingest.GetCollectionConversationEvidence(c.Request.Context(), c.GetString(ownerIDKey), conversation, video, c.Param("kind"), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) collectionConversationFrameImage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	conversation, ok := pathID(c, "conversation_id")
	if !ok {
		return
	}
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	frame, ok := pathID(c, "frame_id")
	if !ok {
		return
	}
	file, digest, err := s.ingest.OpenCollectionConversationFrame(c.Request.Context(), c.GetString(ownerIDKey), conversation, video, frame)
	s.serveFrameImage(c, file, digest, err)
}
