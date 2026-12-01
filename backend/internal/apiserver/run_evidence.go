package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *server) getRunEvidence(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	run, ok := pathID(c, "run_id")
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
	result, err := s.ingest.GetRunEvidence(c.Request.Context(), c.GetString(ownerIDKey), run, video, c.Param("kind"), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) runFrameImage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	run, ok := pathID(c, "run_id")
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
	file, digest, err := s.ingest.OpenRunFrame(c.Request.Context(), c.GetString(ownerIDKey), run, video, frame)
	s.serveFrameImage(c, file, digest, err)
}
