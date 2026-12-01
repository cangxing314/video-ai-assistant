package agentservice

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateRunChecksRequestAndReceiptIdentity(t *testing.T) {
	const token = "fixture-agent-token"
	handoff := RunRequest{
		RunID: "08420f48-8c5d-494f-8802-2e041861bfbe", ScopeManifestRef: "08420f48-8c5d-494f-8802-2e041861bfbe",
		ExecutionEpoch: 7, GraphRevision: "fixture-v1", Question: "素材里提到了什么？",
		SearchLimits: SearchLimits{MemberLimit: 2, HitsPerMember: 3},
	}
	for _, test := range []struct {
		name, receipt string
		status        int
		wantError     bool
	}{
		{
			name: "matching receipt", status: http.StatusOK,
			receipt: fmt.Sprintf(`{"run_id":%q,"execution_epoch":7,"graph_revision":"fixture-v1","status":"validated"}`, handoff.RunID),
		},
		{
			name: "stale epoch", status: http.StatusOK, wantError: true,
			receipt: fmt.Sprintf(`{"run_id":%q,"execution_epoch":6,"graph_revision":"fixture-v1","status":"validated"}`, handoff.RunID),
		},
		{
			name: "wrong graph", status: http.StatusOK, wantError: true,
			receipt: fmt.Sprintf(`{"run_id":%q,"execution_epoch":7,"graph_revision":"other","status":"validated"}`, handoff.RunID),
		},
		{
			name: "unauthorized", status: http.StatusUnauthorized, wantError: true,
			receipt: handoff.Question,
		},
		{
			name: "oversize receipt", status: http.StatusOK, wantError: true,
			receipt: strings.Repeat(" ", 4097),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/runs/validate" ||
					r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Content-Type") != "application/json" {
					t.Error("invalid Agent handoff request")
				}
				var got RunRequest
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != handoff {
					t.Errorf("unexpected payload: %+v, %v", got, err)
				}
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.receipt))
			}))
			defer remote.Close()
			client, err := NewClient(remote.URL, token)
			if err != nil {
				t.Fatal(err)
			}
			err = client.ValidateRun(t.Context(), handoff)
			if (err != nil) != test.wantError || (err != nil && strings.Contains(err.Error(), handoff.Question)) {
				t.Fatalf("unexpected handoff result: %v", err)
			}
		})
	}
}

func TestAgentClientDoesNotFollowRedirects(t *testing.T) {
	unexpected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("Agent handoff followed a redirect")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer unexpected.Close()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, unexpected.URL, http.StatusTemporaryRedirect)
	}))
	defer remote.Close()
	client, err := NewClient(remote.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ValidateRun(t.Context(), RunRequest{}); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("unexpected redirect result: %v", err)
	}
}
