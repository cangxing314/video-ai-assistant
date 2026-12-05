package embedding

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
	"unicode/utf8"

	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/observability"
)

const maxResponseBytes = 1 << 20

var ErrResponseUnknown = errors.New("embedding usage could not be verified")

type Client struct {
	endpoint, apiKey, model string
	dimension               int
	http                    *http.Client
}

type Result struct {
	Model  string
	Vector []float32
	Usage  modelquota.Usage
}

func (client *Client) Model() string { return client.model }

func NewClient(baseURL, apiKey, model string, dimension int) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("embedding base URL must be an HTTP or HTTPS URL without credentials, query or fragment")
	}
	if strings.TrimSpace(model) == "" || dimension <= 0 {
		return nil, errors.New("embedding model and positive dimension are required")
	}
	host := base.Hostname()
	if apiKey != "" && base.Scheme == "http" && !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("embedding requests with an API key require HTTPS outside loopback")
	}
	return &Client{
		endpoint: base.JoinPath("embeddings").String(), apiKey: apiKey, model: model, dimension: dimension,
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func (client *Client) Embed(ctx context.Context, text string) (Result, error) {
	return client.EmbedWithRequestID(ctx, text, "")
}

func (client *Client) EmbedWithRequestID(ctx context.Context, text, callID string) (_ Result, err error) {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) {
		return Result{}, errors.New("embedding input must be nonempty UTF-8 text")
	}
	body, err := json.Marshal(struct {
		Model          string `json:"model"`
		Input          string `json:"input"`
		EncodingFormat string `json:"encoding_format"`
	}{Model: client.model, Input: text, EncodingFormat: "float"})
	if err != nil {
		return Result{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	if callID != "" {
		request.Header.Set("X-Client-Request-Id", callID)
	}
	if client.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+client.apiKey)
	}
	defer func() { observability.ObserveModelCall(ctx, "embedding", err) }()
	response, err := client.http.Do(request)
	if err != nil {
		return Result{}, fmt.Errorf("%w: embedding request failed: %w", ErrResponseUnknown, err)
	}
	defer response.Body.Close()
	requestID := response.Header.Get("X-Request-Id")
	if response.StatusCode != http.StatusOK {
		result := Result{Usage: modelquota.Usage{ProviderRequestID: requestID}}
		if response.StatusCode >= http.StatusInternalServerError {
			return result, fmt.Errorf("%w: embedding provider returned HTTP %d", ErrResponseUnknown, response.StatusCode)
		}
		return result, fmt.Errorf("embedding provider returned HTTP %d", response.StatusCode)
	}
	result, err := readEmbedding(response.Body, client.dimension)
	if requestID != "" {
		result.Usage.ProviderRequestID = requestID
	}
	return result, err
}

func readEmbedding(body io.Reader, dimension int) (Result, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return Result{}, fmt.Errorf("%w: read embedding response: %w", ErrResponseUnknown, err)
	}
	if len(data) > maxResponseBytes {
		return Result{}, errors.New("embedding response is too large")
	}
	var reply struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			TotalTokens *int64 `json:"total_tokens"`
		} `json:"usage"`
		Data []struct {
			Index     *int       `json:"index"`
			Embedding []*float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return Result{}, errors.New("embedding provider returned invalid JSON or vector values")
	}
	result := Result{Model: reply.Model, Usage: modelquota.Usage{ProviderRequestID: reply.ID, Tokens: reply.Usage.TotalTokens}}
	if strings.TrimSpace(reply.Model) == "" || len(reply.Data) != 1 || reply.Data[0].Index == nil || *reply.Data[0].Index != 0 {
		return result, errors.New("embedding response must contain a model and one vector at index 0")
	}
	values := reply.Data[0].Embedding
	if len(values) != dimension {
		return result, fmt.Errorf("embedding dimension %d does not match configured dimension %d", len(values), dimension)
	}
	vector := make([]float32, dimension)
	nonzero := false
	for i, value := range values {
		if value == nil {
			return result, fmt.Errorf("embedding component %d is null", i)
		}
		vector[i] = *value
		nonzero = nonzero || *value != 0
	}
	// 全零向量无法用于余弦相似度计算。
	if !nonzero {
		return result, errors.New("embedding provider returned a zero vector")
	}
	result.Vector = vector
	return result, nil
}
