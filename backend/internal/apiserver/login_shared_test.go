package apiserver

import (
	"io"
	"os"
	"testing"

	"github.com/redis/go-redis/v9"

	"videoassistant/backend/internal/auth"
	"videoassistant/backend/migrations"
)

func TestLoginRateLimitSharedAcrossInstances(t *testing.T) {
	port := os.Getenv("TASK_TEST_REDIS_PORT")
	if port == "" {
		t.Skip("set TASK_TEST_REDIS_PORT to use an isolated Redis instance")
	}
	db := testDatabase(t)
	if err := migrations.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:" + port, MaxRetries: -1})
	defer client.Close()
	limiter := auth.NewRedisLimiter(client)
	first := testHandlerWithLimiter(t, db, io.Discard, nil, limiter)
	second := testHandlerWithLimiter(t, db, io.Discard, nil, limiter)

	account := map[string]string{"account": "shared-login-limit", "password": "fixture password"}
	registerAndLogin(t, first, account)
	wrong := map[string]string{"account": account["account"], "password": "wrong password"}
	for attempt := 0; attempt < 5; attempt++ {
		handler := first
		if attempt%2 == 1 {
			handler = second
		}
		wantStatus(t, request(handler, "POST", "/api/v1/auth/login", "", "", wrong), 401)
	}
	reply := request(second, "POST", "/api/v1/auth/login", "", "", wrong)
	wantStatus(t, reply, 429)
	wantCode(t, reply, "TOO_MANY_ATTEMPTS")
	if reply.Header().Get("Retry-After") != "900" {
		t.Fatalf("expected Retry-After, got %q", reply.Header().Get("Retry-After"))
	}

	other := map[string]string{"account": "shared-login-other", "password": "fixture password"}
	registerAndLogin(t, first, other)
	wantStatus(t, request(first, "POST", "/api/v1/auth/login", "", "", other), 200)
}
