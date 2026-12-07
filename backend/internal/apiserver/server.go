package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"videoassistant/backend/internal/auth"
	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/evaluation"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/notes"
	"videoassistant/backend/internal/observability"
	"videoassistant/backend/internal/tasks"
)

type server struct {
	auth          *auth.Service
	collections   *collections.Service
	ingest        *ingest.Service
	conversations *conversations.Repository
	evaluation    *evaluation.Repository
	notes         *notes.Repository
	exportSlots   chan struct{}
	tasks         *tasks.Repository
	agentTools    config.AgentToolsConfig
	log           *slog.Logger
}

const (
	requestIDKey = "request_id"
	ownerIDKey   = "owner_id"
)

func New(authService *auth.Service, collectionService *collections.Service, uploadService *ingest.Service,
	conversationRepo *conversations.Repository, noteRepo *notes.Repository, taskRepo *tasks.Repository, ready func(context.Context) error, logger *slog.Logger,
	agentTools config.AgentToolsConfig, reports ...*evaluation.Repository,
) http.Handler {
	s := &server{auth: authService, collections: collectionService, ingest: uploadService,
		conversations: conversationRepo, notes: noteRepo, exportSlots: make(chan struct{}, 2), tasks: taskRepo, log: logger, agentTools: agentTools}
	if len(reports) > 0 {
		s.evaluation = reports[0]
	}
	router := gin.New()
	router.RedirectTrailingSlash = false
	router.HandleMethodNotAllowed = true
	router.Use(s.requestContext)
	router.NoRoute(func(c *gin.Context) {
		problem(c, http.StatusNotFound, "NOT_FOUND", "resource not found", nil)
	})
	router.NoMethod(func(c *gin.Context) {
		problem(c, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed", nil)
	})
	router.GET("/health/live", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	router.GET("/health/ready", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := ready(ctx); err != nil {
			problem(c, http.StatusServiceUnavailable, "DEPENDENCY_UNAVAILABLE", "database is unavailable", nil)
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	api := router.Group("/api/v1")
	api.POST("/auth/register", s.register)
	api.POST("/auth/login", s.login)
	protected := api.Group("/collections", s.requireAuth)
	protected.POST("", s.createCollection)
	protected.GET("", s.listCollections)
	protected.GET("/:collection_id", s.getCollection)
	protected.PATCH("/:collection_id", s.renameCollection)
	protected.GET("/:collection_id/items", s.listMembers)
	protected.GET("/:collection_id/overview", s.collectionOverview)
	if s.notes != nil && s.ingest != nil {
		protected.GET("/:collection_id/export", s.exportCollection)
	}
	protected.PATCH("/:collection_id/items/order", s.moveMember)
	protected.PUT("/:collection_id/items/:video_id", s.addMember)
	protected.DELETE("/:collection_id/items/:video_id", s.removeMember)
	protected.POST("/:collection_id/conversations", s.createCollectionConversation)
	s.registerIngestRoutes(router, api, protected)
	api.POST("/videos/:video_id/conversations", s.requireAuth, s.createVideoConversation)
	api.GET("/conversations/:conversation_id", s.requireAuth, s.getConversation)
	api.POST("/conversations/:conversation_id/messages", s.requireAuth, s.askConversation)
	api.GET("/conversations/:conversation_id/messages", s.requireAuth, s.listChatMessages)
	api.GET("/conversations/:conversation_id/evidence/:kind/:evidence_id", s.requireAuth, s.getConversationEvidence)
	api.GET("/conversations/:conversation_id/frames/:frame_id/image", s.requireAuth, s.conversationFrameImage)
	api.GET("/conversations/:conversation_id/videos/:video_id/evidence/:kind/:evidence_id", s.requireAuth, s.getCollectionConversationEvidence)
	api.GET("/conversations/:conversation_id/videos/:video_id/frames/:frame_id/image", s.requireAuth, s.collectionConversationFrameImage)
	api.GET("/runs/:run_id/web-sources/:source_id", s.requireAuth, s.getWebSource)
	api.GET("/runs/:run_id", s.requireAuth, s.getAgentRun)
	api.GET("/runs/:run_id/events", s.requireAuth, s.agentRunEvents)
	api.POST("/runs/:run_id/cancel", s.requireAuth, s.cancelAgentRun)
	api.GET("/runs/:run_id/videos/:video_id/evidence/:kind/:evidence_id", s.requireAuth, s.getRunEvidence)
	api.GET("/runs/:run_id/videos/:video_id/frames/:frame_id/image", s.requireAuth, s.runFrameImage)
	s.registerNotes(api)
	s.registerEvaluation(api)
	taskRoutes := api.Group("/tasks/:task_id", s.requireAuth)
	api.GET("/tasks", s.requireAuth, s.listTaskHistory)
	taskRoutes.GET("", s.getTask)
	taskRoutes.GET("/attempts", s.listTaskAttempts)
	taskRoutes.POST("/retry", s.retryTask)
	taskRoutes.POST("/cancel", s.cancelTask)
	s.registerAgentTools(router)
	return router
}

func (s *server) requestContext(c *gin.Context) {
	start := time.Now()
	id := uuid.NewString()
	c.Set(requestIDKey, id)
	c.Header("X-Request-ID", id)
	timeout := 10 * time.Second
	switch c.FullPath() {
	case ingest.UploadDataPath + "/:upload_id":
		timeout = 5 * time.Minute
	case ingest.PlaybackDataPath + "/:video_id":
		timeout = 5 * time.Minute
	case "/api/v1/videos/:video_id/progress":
		timeout = 45 * time.Second
	case "/api/v1/videos/:video_id/frames":
		if c.Request.Method == http.MethodPost {
			timeout = 30 * time.Second
		}
	case "/api/v1/videos", "/api/v1/import-batches/:batch_id/confirm", "/api/v1/import-batches/:batch_id/items/:item_id/confirm":
		timeout = 3 * time.Minute
	case "/api/v1/notes/:note_id/proposals":
		timeout = 20 * time.Second
	case "/api/v1/link-imports":
		if c.Request.Method == http.MethodPost {
			timeout = ingest.LinkImportRequestTimeout
		}
	}
	controller := http.NewResponseController(c.Writer)
	if c.Request.Body != nil && c.Request.Body != http.NoBody {
		_ = controller.SetReadDeadline(start.Add(timeout))
		defer controller.SetReadDeadline(time.Time{})
		c.Request.Body = deadlineBody{ReadCloser: c.Request.Body, controller: controller}
	}
	_ = controller.SetWriteDeadline(start.Add(timeout + 5*time.Second))
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()
	c.Request = c.Request.WithContext(observability.WithRequestID(ctx, id))
	defer func() {
		if recover() != nil {
			if !c.Writer.Written() {
				problem(c, http.StatusInternalServerError, "INTERNAL_ERROR", "internal error", nil)
			}
			s.log.Error("request panicked", "request_id", id, "route", c.FullPath())
		}
		s.log.Info("request completed", "request_id", id, "method", c.Request.Method,
			"route", c.FullPath(), "status", c.Writer.Status(), "duration_ms", time.Since(start).Milliseconds())
	}()
	c.Next()
}

// Keep the deadline while the request body is being read. Once it is consumed
// net/http starts reading the connection in the background to detect a disconnect.
type deadlineBody struct {
	io.ReadCloser
	controller *http.ResponseController
}

func (b deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		_ = b.controller.SetReadDeadline(time.Time{})
	}
	return n, err
}

func (b deadlineBody) Close() error {
	err := b.ReadCloser.Close()
	_ = b.controller.SetReadDeadline(time.Time{})
	return err
}

func (s *server) requireAuth(c *gin.Context) {
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 4096 {
		s.serviceError(c, auth.ErrUnauthenticated)
		return
	}
	id, err := s.auth.Authenticate(c.Request.Context(), parts[1])
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.Set(ownerIDKey, id)
	c.Next()
}

type credentials struct {
	Account  string `json:"account"`
	Password string `json:"password"`
}

func (s *server) register(c *gin.Context) {
	var input credentials
	if !decodeJSON(c, &input) {
		return
	}
	user, err := s.auth.Register(c.Request.Context(), input.Account, input.Password)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, user)
}

func (s *server) login(c *gin.Context) {
	var input credentials
	if !decodeJSON(c, &input) {
		return
	}
	token, err := s.auth.Login(c.Request.Context(), input.Account, input.Password, c.ClientIP())
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, token)
}

func (s *server) serviceError(c *gin.Context, err error) {
	var revision collections.RevisionConflict
	var noteRevision notes.RevisionConflict
	var badInput ingest.InvalidInput
	var evalInput evaluation.InvalidInput
	switch {
	case errors.Is(err, auth.ErrTooManyAttempts):
		c.Header("Retry-After", "900")
		problem(c, http.StatusTooManyRequests, "TOO_MANY_ATTEMPTS", "too many failed login attempts", nil)
	case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, idempotency.ErrInvalidKey),
		errors.Is(err, conversations.ErrInvalidRunInput), errors.Is(err, notes.ErrInvalidInput), errors.Is(err, notes.ErrInvalidChapters),
		errors.Is(err, collections.ErrInvalidTitle), errors.Is(err, collections.ErrInvalidCursor), errors.As(err, &badInput), errors.As(err, &evalInput):
		invalid(c, err.Error())
	case errors.Is(err, auth.ErrUnauthenticated):
		c.Header("WWW-Authenticate", "Bearer")
		problem(c, http.StatusUnauthorized, "UNAUTHENTICATED", "missing or invalid credentials", nil)
	case errors.Is(err, auth.ErrAccountExists):
		problem(c, http.StatusConflict, "ACCOUNT_EXISTS", "account already exists", nil)
	case errors.Is(err, collections.ErrNotFound), errors.Is(err, conversations.ErrNotFound),
		errors.Is(err, ingest.ErrNotFound), errors.Is(err, tasks.ErrNotFound), errors.Is(err, notes.ErrNotFound):
		problem(c, http.StatusNotFound, "NOT_FOUND", "resource not found", nil)
	case errors.Is(err, idempotency.ErrConflict):
		problem(c, http.StatusConflict, "IDEMPOTENCY_CONFLICT", err.Error(), nil)
	case errors.Is(err, conversations.ErrRunExecutionChanged):
		problem(c, http.StatusConflict, "RUN_EXECUTION_CHANGED", err.Error(), nil)
	case errors.Is(err, conversations.ErrConversationBusy):
		problem(c, http.StatusConflict, "CONVERSATION_BUSY", err.Error(), nil)
	case errors.Is(err, conversations.ErrScopeChanged):
		problem(c, http.StatusConflict, "SCOPE_CHANGED", err.Error(), nil)
	case errors.Is(err, tasks.ErrNotRetryable):
		problem(c, http.StatusConflict, "TASK_NOT_RETRYABLE", err.Error(), nil)
	case errors.As(err, &revision):
		problem(c, http.StatusConflict, "REVISION_CONFLICT", revision.Error(), gin.H{"current_revision": revision.Current})
	case errors.As(err, &noteRevision):
		problem(c, http.StatusConflict, "REVISION_CONFLICT", noteRevision.Error(), gin.H{"current_revision": noteRevision.Current})
	case errors.Is(err, notes.ErrProposalNotReady):
		problem(c, http.StatusConflict, "PROPOSAL_NOT_READY", err.Error(), nil)
	case errors.Is(err, notes.ErrModelUnavailable):
		problem(c, http.StatusServiceUnavailable, "NOTE_MODEL_UNAVAILABLE", err.Error(), nil)
	case errors.Is(err, evaluation.ErrUnavailable):
		problem(c, http.StatusServiceUnavailable, "EVALUATION_UNAVAILABLE", err.Error(), nil)
	case errors.Is(err, evaluation.ErrIncomparable):
		problem(c, http.StatusConflict, "EVALUATION_INCOMPARABLE", err.Error(), nil)
	case errors.Is(err, ingest.ErrVersionChanged), errors.Is(err, conversations.ErrVersionChanged):
		problem(c, http.StatusConflict, "VERSION_CHANGED", err.Error(), nil)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		problem(c, http.StatusServiceUnavailable, "DEPENDENCY_UNAVAILABLE", "request could not complete in time", nil)
	default:
		if s.reportUploadError(c, err) {
			return
		}
		s.log.Error("request failed", "request_id", c.GetString(requestIDKey), "route", c.FullPath(),
			"error_type", fmt.Sprintf("%T", err))
		problem(c, http.StatusInternalServerError, "INTERNAL_ERROR", "internal error", nil)
	}
}

func problem(c *gin.Context, status int, code, message string, details gin.H) {
	body := gin.H{"code": code, "message": message}
	if details != nil {
		body["details"] = details
	}
	c.AbortWithStatusJSON(status, gin.H{"request_id": c.GetString(requestIDKey), "error": body})
}

func invalid(c *gin.Context, message string) {
	problem(c, http.StatusBadRequest, "VALIDATION_ERROR", message, nil)
}

func decodeJSON(c *gin.Context, value any) bool {
	return decodeJSONLimit(c, value, 64<<10)
}

func decodeJSONLimit(c *gin.Context, value any, bytes int64) bool {
	contentType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || contentType != "application/json" {
		problem(c, http.StatusUnsupportedMediaType, "VALIDATION_ERROR", "Content-Type must be application/json", nil)
		return false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, bytes)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		invalid(c, "invalid JSON request body")
		return false
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		invalid(c, "request body must contain one JSON object")
		return false
	}
	return true
}

func pathID(c *gin.Context, name string) (string, bool) {
	return validateID(c, name, c.Param(name))
}

func validateID(c *gin.Context, name, value string) (string, bool) {
	id, err := uuid.Parse(value)
	if err != nil || len(value) != 36 {
		invalid(c, name+" must be a UUID")
		return "", false
	}
	return id.String(), true
}
