package apiserver

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/auth"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/indexing"
)

func (s *server) registerAgentTools(router *gin.Engine) {
	if agentservice.ValidServiceToken(s.agentTools.Token) {
		router.POST("/internal/v1/runs/:run_id/tools/search-transcript", s.requireInternalAgent, s.searchAgentTranscript)
		router.POST("/internal/v1/runs/:run_id/tools/frame-observations", s.requireInternalAgent, s.agentFrameObservations)
		router.POST("/internal/v1/runs/:run_id/tools/plan", s.requireInternalAgent, s.agentPlan)
	}
}

func (s *server) agentFrameObservations(c *gin.Context) {
	run, ok := pathID(c, "run_id")
	if !ok {
		return
	}
	var input struct {
		ExecutionEpoch uint64 `json:"execution_epoch"`
		StepKey        string `json:"step_key"`
		VideoID        string `json:"video_id"`
		StartMS        *int64 `json:"start_ms"`
		EndMS          *int64 `json:"end_ms"`
		ExcludeFrameID string `json:"exclude_frame_id"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	if input.ExecutionEpoch == 0 || idempotency.Validate(input.StepKey) != nil {
		invalid(c, "a positive execution_epoch and a printable step_key are required")
		return
	}
	window := conversations.FrameWindow{StartMS: input.StartMS, EndMS: input.EndMS}
	if !window.Valid() {
		invalid(c, "start_ms and end_ms must form a valid frame window")
		return
	}
	for _, value := range []struct {
		name string
		id   *string
	}{{"video_id", &input.VideoID}, {"exclude_frame_id", &input.ExcludeFrameID}} {
		if *value.id != "" {
			*value.id, ok = validateID(c, value.name, *value.id)
			if !ok {
				return
			}
		}
	}
	window.VideoID, window.ExcludeFrameID = input.VideoID, input.ExcludeFrameID
	done, err := s.conversations.StartEvaluationTool(c.Request.Context(), run, input.ExecutionEpoch, input.StepKey, "frames")
	if err != nil {
		s.serviceError(c, err)
		return
	}
	items, err := s.conversations.ReadAgentFrameObservations(c.Request.Context(), run, input.ExecutionEpoch, window)
	done(err)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (s *server) agentPlan(c *gin.Context) {
	run, ok := pathID(c, "run_id")
	if !ok {
		return
	}
	var input struct {
		ExecutionEpoch uint64 `json:"execution_epoch"`
		StepKey        string `json:"step_key"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	if input.ExecutionEpoch == 0 || idempotency.Validate(input.StepKey) != nil {
		invalid(c, "a positive execution_epoch and a printable step_key are required")
		return
	}
	done, err := s.conversations.StartEvaluationTool(c.Request.Context(), run, input.ExecutionEpoch, input.StepKey, "plan")
	if err != nil {
		s.serviceError(c, err)
		return
	}
	plan, err := s.conversations.PlanAgentRun(c.Request.Context(), run, input.ExecutionEpoch, input.StepKey)
	done(err)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, plan)
}

func (s *server) requireInternalAgent(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") ||
		subtle.ConstantTimeCompare([]byte(parts[1]), []byte(s.agentTools.Token)) != 1 {
		s.serviceError(c, auth.ErrUnauthenticated)
		return
	}
	c.Next()
}

func (s *server) searchAgentTranscript(c *gin.Context) {
	run, ok := pathID(c, "run_id")
	if !ok {
		return
	}
	var input struct {
		ExecutionEpoch uint64 `json:"execution_epoch"`
		StepKey        string `json:"step_key"`
		Query          string `json:"query"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	if input.ExecutionEpoch == 0 || idempotency.Validate(input.StepKey) != nil {
		invalid(c, "a positive execution_epoch and a printable step_key are required")
		return
	}
	if err := indexing.ValidateTranscriptQuery(input.Query); err != nil {
		invalid(c, err.Error())
		return
	}
	done, err := s.conversations.StartEvaluationTool(c.Request.Context(), run, input.ExecutionEpoch, input.StepKey, "transcript")
	if err != nil {
		s.serviceError(c, err)
		return
	}
	result, err := s.conversations.SearchAgentTranscript(c.Request.Context(), run, input.ExecutionEpoch, input.Query, s.agentTools)
	done(err)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
