package apiserver

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/storage"
)

func (s *server) registerIngestRoutes(router *gin.Engine, api, collections *gin.RouterGroup) {
	api.POST("/uploads", s.requireAuth, s.createUpload)
	api.GET("/uploads/:upload_id", s.requireAuth, s.resumeUpload)
	router.PUT(ingest.UploadDataPath+"/:upload_id", s.putUpload)
	api.POST("/videos", s.requireAuth, s.confirmVideo)
	api.GET("/videos/:video_id", s.requireAuth, s.getVideo)
	api.DELETE("/videos/:video_id", s.requireAuth, s.deleteVideo)
	api.GET("/videos/:video_id/transcript", s.requireAuth, s.listTranscript)
	api.GET("/videos/:video_id/versions/:version_id/evidence/:kind/:evidence_id", s.requireAuth, s.getSourceEvidence)
	api.GET("/videos/:video_id/summary", s.requireAuth, s.getVideoSummary)
	api.GET("/videos/:video_id/chapters", s.requireAuth, s.getVideoChapters)
	api.GET("/videos/:video_id/playback", s.requireAuth, s.issuePlayback)
	api.GET("/videos/:video_id/progress", s.requireAuth, s.videoProgress)
	api.POST("/videos/:video_id/frames", s.requireAuth, s.captureFrame)
	api.GET("/videos/:video_id/frames", s.requireAuth, s.listFrames)
	api.GET("/videos/:video_id/frames/:frame_id/image", s.requireAuth, s.frameImage)
	api.POST("/videos/:video_id/frames/:frame_id/analyses", s.requireAuth, s.startFrameAnalysis)
	api.GET("/videos/:video_id/frames/:frame_id/analyses", s.requireAuth, s.listFrameAnalyses)
	api.GET("/videos/:video_id/chapter-frames", s.requireAuth, s.getChapterFrames)
	api.GET("/videos/:video_id/illustrated-note", s.requireAuth, s.getIllustratedNote)
	router.GET(ingest.PlaybackDataPath+"/:video_id", s.playbackData)
	router.HEAD(ingest.PlaybackDataPath+"/:video_id", s.playbackData)
	api.PUT("/videos/:video_id/versions/:version_id/processing-options", s.requireAuth, s.addProcessingOptions)
	collections.POST("/:collection_id/import-batches", s.createBatch)
	api.GET("/import-batches", s.requireAuth, s.listImportBatches)
	api.GET("/link-imports", s.requireAuth, s.listLinkImports)
	api.POST("/link-imports", s.requireAuth, s.importVideoLink)
	batches := api.Group("/import-batches/:batch_id", s.requireAuth)
	batches.GET("", s.getBatch)
	batches.POST("/confirm", s.confirmBatch)
	batches.POST("/items/:item_id/confirm", s.confirmItem)
	batches.POST("/cancel", s.cancelBatch)
	batches.POST("/items/:item_id/cancel", s.cancelImportItem)
}

func (s *server) createUpload(c *gin.Context) {
	var input ingest.UploadRequest
	if !decodeJSON(c, &input) {
		return
	}
	result, err := s.ingest.CreateUpload(c.Request.Context(), c.GetString(ownerIDKey), c.GetHeader("Idempotency-Key"), input)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, result)
}

func (s *server) putUpload(c *gin.Context) {
	id, ok := pathID(c, "upload_id")
	if !ok {
		return
	}
	err := s.ingest.PutUpload(c.Request.Context(), id, c.Query("signature"), c.GetHeader("Content-Type"),
		c.Request.ContentLength, c.Request.Body)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *server) resumeUpload(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if id, ok := pathID(c, "upload_id"); ok {
		grant, err := s.ingest.ResumeUpload(c.Request.Context(), c.GetString(ownerIDKey), id)
		s.noteResponse(c, http.StatusOK, grant, err)
	}
}

func (s *server) confirmVideo(c *gin.Context) {
	var input ingest.Selection
	if !decodeJSON(c, &input) {
		return
	}
	result, err := s.ingest.ConfirmVideo(c.Request.Context(), c.GetString(ownerIDKey), c.GetHeader("Idempotency-Key"), input)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, result)
}

func (s *server) getVideo(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	result, err := s.ingest.GetVideo(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) deleteVideo(c *gin.Context) {
	id, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	if err := s.ingest.DeleteVideo(c.Request.Context(), c.GetString(ownerIDKey), id); err != nil {
		s.serviceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *server) getVideoSummary(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	result, err := s.ingest.GetVideoSummary(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) listTranscript(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	limit, ok := pageLimit(c)
	if !ok {
		return
	}
	page, err := s.ingest.ListTranscript(c.Request.Context(), c.GetString(ownerIDKey), video, c.Query("cursor"), c.Query("q"), limit)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

func (s *server) addProcessingOptions(c *gin.Context) {
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	version, ok := pathID(c, "version_id")
	if !ok {
		return
	}
	var input struct {
		Options []string `json:"processing_options"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	result, err := s.ingest.AddProcessingOptions(c.Request.Context(), c.GetString(ownerIDKey), video, version, input.Options)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) createBatch(c *gin.Context) {
	id, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	var input struct {
		Items []ingest.Selection `json:"items"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	result, err := s.ingest.CreateBatch(c.Request.Context(), c.GetString(ownerIDKey), id, c.GetHeader("Idempotency-Key"), input.Items)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, result)
}

func (s *server) getBatch(c *gin.Context) {
	id, ok := pathID(c, "batch_id")
	if !ok {
		return
	}
	result, err := s.ingest.GetBatch(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *server) confirmBatch(c *gin.Context) {
	id, ok := pathID(c, "batch_id")
	if !ok {
		return
	}
	result, err := s.ingest.ConfirmBatch(c.Request.Context(), c.GetString(ownerIDKey), id, c.GetHeader("Idempotency-Key"))
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, result)
}

func (s *server) confirmItem(c *gin.Context) {
	batch, ok := pathID(c, "batch_id")
	if !ok {
		return
	}
	item, ok := pathID(c, "item_id")
	if !ok {
		return
	}
	result, err := s.ingest.ConfirmItem(c.Request.Context(), c.GetString(ownerIDKey), batch, item, c.GetHeader("Idempotency-Key"))
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, result)
}

func (s *server) reportUploadError(c *gin.Context, err error) bool {
	var status int
	switch {
	case errors.Is(err, storage.ErrSizeMismatch), errors.Is(err, storage.ErrDigestMismatch):
		status = http.StatusBadRequest
	case errors.Is(err, storage.ErrIncomplete), errors.Is(err, ingest.ErrUploadClaimed):
		status = http.StatusConflict
	case errors.Is(err, ingest.ErrUploadExpired):
		status = http.StatusGone
	case errors.Is(err, ingest.ErrInvalidMedia), errors.Is(err, ingest.ErrMediaTooLong):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, ingest.ErrWrongMediaType):
		problem(c, http.StatusUnsupportedMediaType, "VALIDATION_ERROR", err.Error(), nil)
		return true
	default:
		return false
	}
	problem(c, status, ingest.ErrorCode(err), err.Error(), nil)
	return true
}
