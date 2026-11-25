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
)

type server struct {
	auth        *auth.Service
	collections *collections.Service
	log         *slog.Logger
}

const (
	requestIDKey = "request_id"
	ownerIDKey   = "owner_id"
)

func New(authService *auth.Service, collectionService *collections.Service, ready func(context.Context) error, logger *slog.Logger) http.Handler {
	s := &server{auth: authService, collections: collectionService, log: logger}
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
	protected.PATCH("/:collection_id/items/order", s.moveMember)
	protected.PUT("/:collection_id/items/:video_id", s.addMember)
	protected.DELETE("/:collection_id/items/:video_id", s.removeMember)
	return router
}

func (s *server) requestContext(c *gin.Context) {
	start := time.Now()
	id := uuid.NewString()
	c.Set(requestIDKey, id)
	c.Header("X-Request-ID", id)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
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
	token, err := s.auth.Login(c.Request.Context(), input.Account, input.Password)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, token)
}

func (s *server) serviceError(c *gin.Context, err error) {
	var revision collections.RevisionConflict
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, collections.ErrInvalidKey),
		errors.Is(err, collections.ErrInvalidTitle), errors.Is(err, collections.ErrInvalidCursor):
		invalid(c, err.Error())
	case errors.Is(err, auth.ErrUnauthenticated):
		c.Header("WWW-Authenticate", "Bearer")
		problem(c, http.StatusUnauthorized, "UNAUTHENTICATED", "missing or invalid credentials", nil)
	case errors.Is(err, auth.ErrAccountExists):
		problem(c, http.StatusConflict, "ACCOUNT_EXISTS", "account already exists", nil)
	case errors.Is(err, collections.ErrNotFound):
		problem(c, http.StatusNotFound, "NOT_FOUND", "resource not found", nil)
	case errors.Is(err, collections.ErrIdempotencyConflict):
		problem(c, http.StatusConflict, "IDEMPOTENCY_CONFLICT", err.Error(), nil)
	case errors.As(err, &revision):
		problem(c, http.StatusConflict, "REVISION_CONFLICT", revision.Error(), gin.H{"current_revision": revision.Current})
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		problem(c, http.StatusServiceUnavailable, "DEPENDENCY_UNAVAILABLE", "request could not complete in time", nil)
	default:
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
	contentType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || contentType != "application/json" {
		problem(c, http.StatusUnsupportedMediaType, "VALIDATION_ERROR", "Content-Type must be application/json", nil)
		return false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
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
