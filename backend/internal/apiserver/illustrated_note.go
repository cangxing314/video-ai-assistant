package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *server) getIllustratedNote(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	note, err := s.ingest.GetIllustratedNote(c.Request.Context(), c.GetString(ownerIDKey), video)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, note)
}
