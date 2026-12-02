package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/conversations"
)

func (s *server) askConversation(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "conversation_id")
	if !ok {
		return
	}
	var body struct {
		Content    string `json:"content"`
		PlaybackMS *int64 `json:"playback_ms"`
		VideoID    string `json:"video_id"`
		WebEnabled bool   `json:"web_enabled"`
	}
	if !decodeJSON(c, &body) {
		return
	}
	if body.VideoID != "" {
		body.VideoID, ok = validateID(c, "video_id", body.VideoID)
		if !ok {
			return
		}
	}
	if !agentservice.ValidServiceToken(s.agentTools.Token) {
		problem(c, http.StatusServiceUnavailable, "AGENT_UNAVAILABLE", "Agent service is not configured", nil)
		return
	}
	run, err := s.conversations.PrepareRun(c.Request.Context(), c.GetString(ownerIDKey), id, c.GetHeader("Idempotency-Key"),
		conversations.PrepareRunInput{
			Question: body.Content, GraphRevision: agentservice.CollaborationRevision,
			SearchLimits: conversations.RunSearchLimits{MemberLimit: 8, HitsPerMember: 4},
			PlaybackMS:   body.PlaybackMS, PlaybackVideoID: body.VideoID, WebEnabled: body.WebEnabled,
		})
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"run_id": run.ID, "status": run.Status, "events_url": "/api/v1/runs/" + run.ID + "/events"})
}

func (s *server) cancelAgentRun(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "run_id")
	if !ok {
		return
	}
	view, err := s.conversations.CancelAgentRun(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, view)
}

func (s *server) getAgentRun(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "run_id")
	if !ok {
		return
	}
	view, err := s.conversations.GetAgentRun(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

func (s *server) listChatMessages(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "conversation_id")
	if !ok {
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "20"))
	if err != nil || limit < 1 || limit > 100 {
		invalid(c, "limit must be between 1 and 100")
		return
	}
	after, err := strconv.ParseUint(c.DefaultQuery("cursor", "0"), 10, 64)
	if err != nil {
		invalid(c, "invalid message cursor")
		return
	}
	messages, next, err := s.conversations.ListAgentMessages(c.Request.Context(), c.GetString(ownerIDKey), id, after, limit)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	var cursor *string
	if next != 0 {
		value := strconv.FormatUint(next, 10)
		cursor = &value
	}
	c.JSON(http.StatusOK, gin.H{"items": messages, "next_cursor": cursor})
}

func (s *server) agentRunEvents(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := pathID(c, "run_id")
	if !ok {
		return
	}
	var after uint64
	if last := c.GetHeader("Last-Event-ID"); last != "" {
		run, value, found := strings.Cut(last, ":")
		seq, err := strconv.ParseUint(value, 10, 64)
		if !found || run != id || err != nil || seq == 0 {
			invalid(c, "Last-Event-ID must belong to this run")
			return
		}
		after = seq
	}
	events, err := s.conversations.ReadAgentEvents(c.Request.Context(), c.GetString(ownerIDKey), id, after)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("X-Accel-Buffering", "no")
	_, _ = c.Writer.WriteString("retry: 1000\n\n")
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(c.Writer, "id: %s:%d\nevent: %s\ndata: %s\n\n", id, event.Seq, event.Type, data); err != nil {
			return
		}
	}
}
