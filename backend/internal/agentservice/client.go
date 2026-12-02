package agentservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type SearchLimits struct {
	MemberLimit   int `json:"member_limit"`
	HitsPerMember int `json:"hits_per_member"`
}

type RunRequest struct {
	RunID            string       `json:"run_id"`
	ExecutionEpoch   uint64       `json:"execution_epoch"`
	GraphRevision    string       `json:"graph_revision"`
	Question         string       `json:"question"`
	ScopeManifestRef string       `json:"scope_manifest_ref"`
	SearchLimits     SearchLimits `json:"search_limits"`
	PlaybackMS       *int64       `json:"playback_ms,omitempty"`
	PlaybackVideoID  string       `json:"playback_video_id,omitempty"`
	WebEnabled       bool         `json:"web_enabled,omitempty"`
	VisualEnabled    *bool        `json:"visual_enabled,omitempty"`
}

type Client struct {
	base  *url.URL
	token string
	http  *http.Client
}

func NewClient(baseURL, token string) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("invalid Agent service base URL")
	}
	host := base.Hostname()
	if base.Scheme == "http" && !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("the Agent service requires HTTPS outside loopback")
	}
	if !ValidServiceToken(token) {
		return nil, errors.New("INTERNAL_SERVICE_TOKEN must be configured")
	}
	return &Client{
		base:  base,
		token: token,
		http: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func ValidServiceToken(token string) bool {
	return token != "" && token != "CHANGE_ME" && strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) < 0
}

// ValidateRun sends a prepared request to Python and checks the returned execution identity.
func (c *Client) ValidateRun(ctx context.Context, handoff RunRequest) error {
	receipt, err := c.postRun(ctx, "validate", handoff, 5*time.Second, 4096)
	if err != nil {
		return err
	}
	var reply struct {
		RunID          string  `json:"run_id"`
		ExecutionEpoch *uint64 `json:"execution_epoch"`
		GraphRevision  string  `json:"graph_revision"`
		Status         string  `json:"status"`
	}
	if json.Unmarshal(receipt, &reply) != nil || reply.Status != "validated" ||
		reply.RunID != handoff.RunID || reply.ExecutionEpoch == nil || *reply.ExecutionEpoch != handoff.ExecutionEpoch ||
		reply.GraphRevision != handoff.GraphRevision {
		return errors.New("Agent returned an invalid run receipt")
	}
	return nil
}

func (c *Client) postRun(ctx context.Context, action string, handoff RunRequest, timeout time.Duration, maxBytes int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := json.Marshal(handoff)
	if err != nil {
		return nil, err
	}
	endpoint := c.base.JoinPath("internal/v1/runs", action)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("Agent %s request failed: %w", action, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Agent %s returned HTTP %d", action, response.StatusCode)
	}
	receipt, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read Agent %s response: %w", action, err)
	}
	if int64(len(receipt)) > maxBytes {
		return nil, errors.New("Agent response is too large")
	}
	return receipt, nil
}
