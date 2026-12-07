package auth

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestRedisLimiterBlocksAndClears(t *testing.T) {
	port := os.Getenv("TASK_TEST_REDIS_PORT")
	if port == "" {
		t.Skip("set TASK_TEST_REDIS_PORT to use an isolated Redis instance")
	}
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:" + port, MaxRetries: -1})
	defer client.Close()
	ctx := context.Background()
	limiter := NewRedisLimiter(client)
	key := "redis-limiter-" + uuid.NewString()
	defer limiter.Clear(ctx, key)

	for attempt := 1; attempt <= loginAttempts; attempt++ {
		if blocked, err := limiter.Blocked(ctx, key); err != nil || blocked {
			t.Fatalf("attempt %d: blocked=%t err=%v", attempt, blocked, err)
		}
		if err := limiter.Record(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if blocked, err := limiter.Blocked(ctx, key); err != nil || !blocked {
		t.Fatalf("expected Redis to block: blocked=%t err=%v", blocked, err)
	}
	if err := limiter.Clear(ctx, key); err != nil {
		t.Fatal(err)
	}
	if blocked, err := limiter.Blocked(ctx, key); err != nil || blocked {
		t.Fatalf("clear should release the key: blocked=%t err=%v", blocked, err)
	}
}
