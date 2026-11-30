package embedding

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestEmbedSendsTextAndReturnsFloatVector(t *testing.T) {
	const text = " 字幕的开始和结束时间 "
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/compatible-mode/v1/embeddings" ||
			r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected embedding request: %s %s", r.Method, r.URL.Path)
		}
		var input map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["model"] != "model-alias" ||
			input["input"] != text || input["encoding_format"] != "float" || len(input) != 3 {
			t.Errorf("unexpected embedding payload: %v, %v", input, err)
		}
		fmt.Fprint(w, `{"model":"provider-model","data":[{"index":0,"embedding":[0.125,-0.5,0]}]}`)
	}))
	defer server.Close()
	client, err := NewClient(server.URL+"/compatible-mode/v1/", "fixture-key", "model-alias", 3)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Embed(t.Context(), text)
	if err != nil || result.Model != "provider-model" || !slices.Equal(result.Vector, []float32{0.125, -0.5, 0}) {
		t.Fatalf("Embed() = %+v, %v", result, err)
	}
}

func TestReadEmbeddingRejectsInvalidVector(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"wrong dimension", `{"model":"model","data":[{"index":0,"embedding":[0.5]}]}`, "dimension 1 does not match configured dimension 2"},
		{"null coordinate", `{"model":"model","data":[{"index":0,"embedding":[0.5,null]}]}`, "component 1 is null"},
		{"overflow", `{"model":"model","data":[{"index":0,"embedding":[0.5,1e100]}]}`, "invalid JSON or vector values"},
		{"zero vector", `{"model":"model","data":[{"index":0,"embedding":[0,0]}]}`, "zero vector"},
		{"missing index", `{"model":"model","data":[{"embedding":[0.5,1]}]}`, "one vector at index 0"},
		{"missing model", `{"data":[{"index":0,"embedding":[0.5,1]}]}`, "must contain a model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := readEmbedding(strings.NewReader(tc.body), 2); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestEmbedReportsHTTPStatusWithoutResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "provider echoed fixture-key", http.StatusTooManyRequests)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "fixture-key", "model", 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Embed(t.Context(), "sample"); err == nil || err.Error() != "embedding provider returned HTTP 429" {
		t.Fatalf("want provider status without the response body, got %v", err)
	}
}

func TestNewClientRejectsPlaintextRemoteCredentials(t *testing.T) {
	if _, err := NewClient("http://provider.example/v1", "fixture-key", "model", 3); err == nil {
		t.Fatal("an API key requires HTTPS for a remote endpoint")
	}
}
