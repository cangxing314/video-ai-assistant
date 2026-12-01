package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *server) getWebSource(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	run, ok := pathID(c, "run_id")
	if !ok {
		return
	}
	source, ok := pathID(c, "source_id")
	if !ok {
		return
	}
	result, err := s.conversations.GetWebSource(c.Request.Context(), c.GetString(ownerIDKey), run, source)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
