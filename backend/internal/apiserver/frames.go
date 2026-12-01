package apiserver

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"videoassistant/backend/internal/frames"
)

func (s *server) captureFrame(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	var input struct {
		VersionID string `json:"version_id"`
		AtMS      *int64 `json:"at_ms"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	version, ok := validateID(c, "version_id", input.VersionID)
	if !ok {
		return
	}
	if input.AtMS == nil {
		invalid(c, "at_ms is required")
		return
	}
	frame, err := s.ingest.CaptureFrame(c.Request.Context(), c.GetString(ownerIDKey), video, version, *input.AtMS)
	if errors.Is(err, frames.ErrNoFrame) {
		problem(c, http.StatusUnprocessableEntity, "FRAME_UNAVAILABLE", err.Error(), nil)
		return
	}
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, frame)
}

func (s *server) listFrames(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	page, err := s.ingest.ListFrames(c.Request.Context(), c.GetString(ownerIDKey), video)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

func (s *server) getChapterFrames(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	result, err := s.ingest.GetChapterFrames(c.Request.Context(), c.GetString(ownerIDKey), video)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) frameImage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	frame, ok := pathID(c, "frame_id")
	if !ok {
		return
	}
	file, digest, err := s.ingest.OpenFrame(c.Request.Context(), c.GetString(ownerIDKey), video, frame)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	defer file.Close()
	c.Header("Content-Type", "image/jpeg")
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("ETag", `"`+digest+`"`)
	http.ServeContent(c.Writer, c.Request, "frame.jpg", time.Time{}, file)
}
