package apiserver

import (
	"io"
	"testing"

	"videoassistant/backend/migrations"
)

func TestLoginIsRateLimited(t *testing.T) {
	db := testDatabase(t)
	if err := migrations.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	handler := testHandler(t, db, io.Discard, nil)
	account := map[string]string{"account": "login-limit", "password": "fixture password"}
	registerAndLogin(t, handler, account)
	wrong := map[string]string{"account": account["account"], "password": "wrong password"}

	for attempt := 1; attempt <= 5; attempt++ {
		wantStatus(t, request(handler, "POST", "/api/v1/auth/login", "", "", wrong), 401)
	}
	reply := request(handler, "POST", "/api/v1/auth/login", "", "", wrong)
	wantStatus(t, reply, 429)
	wantCode(t, reply, "TOO_MANY_ATTEMPTS")
	if reply.Header().Get("Retry-After") != "900" {
		t.Fatalf("expected Retry-After, got %q", reply.Header().Get("Retry-After"))
	}

	other := map[string]string{"account": "login-other", "password": "fixture password"}
	registerAndLogin(t, handler, other)
	wantStatus(t, request(handler, "POST", "/api/v1/auth/login", "", "", other), 200)
}
