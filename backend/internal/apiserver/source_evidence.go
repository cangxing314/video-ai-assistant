package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *server) getSourceEvidence(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	version, ok := pathID(c, "version_id")
	if !ok {
		return
	}
	id, ok := pathID(c, "evidence_id")
	if !ok {
		return
	}
	result, err := s.ingest.GetSourceEvidence(c.Request.Context(), c.GetString(ownerIDKey), video, version, c.Param("kind"), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
