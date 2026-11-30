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
)

const maxResponseBytes = 1 << 20

type Client struct {
	endpoint, apiKey, model string
	dimension               int
	http                    *http.Client
}

type Result struct {
	Model  string
	Vector []float32
}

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
	if client.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+client.apiKey)
	}
	response, err := client.http.Do(request)
	if err != nil {
		return Result{}, fmt.Errorf("embedding request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("embedding provider returned HTTP %d", response.StatusCode)
	}
	return readEmbedding(response.Body, client.dimension)
}

func readEmbedding(body io.Reader, dimension int) (Result, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return Result{}, fmt.Errorf("read embedding response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return Result{}, errors.New("embedding response is too large")
	}
	var reply struct {
		Model string `json:"model"`
		Data  []struct {
			Index     *int       `json:"index"`
			Embedding []*float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return Result{}, errors.New("embedding provider returned invalid JSON or vector values")
	}
	if strings.TrimSpace(reply.Model) == "" || len(reply.Data) != 1 || reply.Data[0].Index == nil || *reply.Data[0].Index != 0 {
		return Result{}, errors.New("embedding response must contain a model and one vector at index 0")
	}
	values := reply.Data[0].Embedding
	if len(values) != dimension {
		return Result{}, fmt.Errorf("embedding dimension %d does not match configured dimension %d", len(values), dimension)
	}
	vector := make([]float32, dimension)
	nonzero := false
	for i, value := range values {
		if value == nil {
			return Result{}, fmt.Errorf("embedding component %d is null", i)
		}
		vector[i] = *value
		nonzero = nonzero || *value != 0
	}
	// 全零向量无法用于余弦相似度计算。
	if !nonzero {
		return Result{}, errors.New("embedding provider returned a zero vector")
	}
	return Result{Model: reply.Model, Vector: vector}, nil
}
