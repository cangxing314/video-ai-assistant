package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"videoassistant/backend/internal/ingest"
)

func (s *server) getVideoChapters(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	chapters, err := s.ingest.GetVideoChapters(c.Request.Context(), c.GetString(ownerIDKey), video)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, chapters)
}

func (s *server) issuePlayback(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	version := c.Query("version_id")
	if version != "" {
		version, ok = validateID(c, "version_id", version)
		if !ok {
			return
		}
	}
	playback, err := s.ingest.IssueVersionPlayback(c.Request.Context(), c.GetString(ownerIDKey), video, version)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, playback)
}

func (s *server) playbackData(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	file, digest, err := s.ingest.OpenPlayback(c.Request.Context(), video, c.Query("grant"))
	if err != nil {
		s.serviceError(c, err)
		return
	}
	defer file.Close()
	c.Header("Content-Type", "video/mp4")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("ETag", `"`+digest+`"`)
	http.ServeContent(c.Writer, c.Request, "video.mp4", time.Time{}, file)
}

func (s *server) videoProgress(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	header := c.GetHeader("Last-Event-ID")
	version, after, err := progressCursor(header)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	ctx, owner := c.Request.Context(), c.GetString(ownerIDKey)
	page, err := s.ingest.ReadProgress(ctx, owner, video, version, after)
	if err != nil {
		s.serviceError(c, err)
		return
	}

	version = page.VersionID
	var readyID string
	if header == "" {
		after = page.Sequence
		readyID = eventID(version, after)
	}
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("X-Accel-Buffering", "no")
	ready, _ := json.Marshal(gin.H{"version_id": version})
	if err := writeProgress(c, readyID, "progress.ready", ready); err != nil {
		return
	}
	poll := time.NewTicker(time.Second)
	heartbeat := time.NewTicker(10 * time.Second)
	defer poll.Stop()
	defer heartbeat.Stop()
	for {
		for _, event := range page.Events {
			// MySQL drivers may return JSON with spaces, but each SSE data field
			// must remain on a single line.
			payload, err := json.Marshal(event.Payload)
			if err != nil || writeProgress(c, eventID(version, event.Sequence), event.Type, payload) != nil {
				return
			}
			after = event.Sequence
		}
		if len(page.Events) < ingest.ProgressPageSize {
			select {
			case <-ctx.Done():
				return
			case <-heartbeat.C:
				if _, err := fmt.Fprint(c.Writer, ": heartbeat\n\n"); err != nil {
					return
				}
				if http.NewResponseController(c.Writer).Flush() != nil {
					return
				}
				continue
			case <-poll.C:
			}
		}
		page, err = s.ingest.ReadProgress(ctx, owner, video, version, after)
		if errors.Is(err, ingest.ErrVersionChanged) {
			_ = writeProgress(c, "", "progress.reset", []byte("{}"))
		}
		if err != nil {
			return
		}
	}
}

func progressCursor(value string) (string, uint64, error) {
	if value == "" {
		return "", 0, nil
	}
	version, number, ok := strings.Cut(value, ":")
	parsed, idErr := uuid.Parse(version)
	after, seqErr := strconv.ParseUint(number, 10, 64)
	if !ok || len(number) > 20 || idErr != nil || parsed.String() != version || seqErr != nil || strconv.FormatUint(after, 10) != number {
		return "", 0, ingest.InvalidInput("invalid Last-Event-ID")
	}
	return version, after, nil
}

func eventID(version string, seq uint64) string {
	return version + ":" + strconv.FormatUint(seq, 10)
}

func writeProgress(c *gin.Context, id, event string, data []byte) error {
	if id != "" {
		if _, err := fmt.Fprintf(c.Writer, "id: %s\n", id); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	return http.NewResponseController(c.Writer).Flush()
}
