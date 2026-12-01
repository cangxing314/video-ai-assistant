package apiserver

import (
	"errors"
	"net/http"
	"os"
	"testing"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/conversations"
)

func TestAgentRunRequestLoadsFrozenInputsForAnAuthorizedRun(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "agent-handoff-owner", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "agent-handoff-other", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	version := insertConversationTestVersion(t, db, video, 1)
	created := request(handler, "POST", "/api/v1/videos/"+video+"/conversations", token, "agent-handoff",
		map[string]string{"version_id": version})
	wantStatus(t, created, http.StatusCreated)
	conversation := readResponse[conversations.Conversation](t, created)
	repo := conversations.NewRepository(testGORM(t, db))
	input := conversations.PrepareRunInput{
		Question: "素材讲了什么？", GraphRevision: "agent-fixture-v1",
		SearchLimits: conversations.RunSearchLimits{MemberLimit: 1, HitsPerMember: 4},
	}
	run, err := repo.PrepareRun(t.Context(), owner.ID, conversation.ID, "first-run", input)
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "UPDATE runs SET execution_epoch = 7, status = 'running' WHERE id = ?", run.ID)

	repo = conversations.NewRepository(testGORM(t, db))
	handoff, err := repo.AgentRunRequest(t.Context(), owner.ID, run.ID)
	want := agentservice.RunRequest{
		RunID: run.ID, ScopeManifestRef: run.ID, ExecutionEpoch: 7, GraphRevision: input.GraphRevision, Question: input.Question,
		SearchLimits: agentservice.SearchLimits{MemberLimit: 1, HitsPerMember: 4},
	}
	if err != nil || handoff != want {
		t.Fatalf("unexpected handoff: %+v, %v", handoff, err)
	}
	if endpoint := os.Getenv("AGENT_TEST_URL"); endpoint != "" {
		client, err := agentservice.NewClient(endpoint, os.Getenv("INTERNAL_SERVICE_TOKEN"))
		if err != nil {
			t.Fatal(err)
		}
		if err := client.ValidateRun(t.Context(), handoff); err != nil {
			t.Fatal(err)
		}
		t.Log("Persisted Go run was validated by the Python Agent service.")
	}
	denied := func(ownerID string) {
		t.Helper()
		got, err := repo.AgentRunRequest(t.Context(), ownerID, run.ID)
		if !errors.Is(err, conversations.ErrNotFound) || got != (agentservice.RunRequest{}) {
			t.Fatalf("unauthorized handoff returned %+v, %v", got, err)
		}
	}
	denied(other.ID)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
	denied(owner.ID)
}
