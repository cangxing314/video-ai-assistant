package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisLimiter shares failed-login counts across API instances. It uses a fixed
// window: the first failure sets the TTL, later failures only increment the key.
type RedisLimiter struct {
	client *redis.Client
	window time.Duration
	limit  int64
}

func NewRedisLimiter(client *redis.Client) *RedisLimiter {
	return &RedisLimiter{client: client, window: loginWindow, limit: loginAttempts}
}

func (l *RedisLimiter) key(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "auth:login-fail:" + hex.EncodeToString(sum[:])
}

func (l *RedisLimiter) Blocked(ctx context.Context, key string) (bool, error) {
	if l == nil || l.client == nil {
		return false, nil
	}
	count, err := l.client.Get(ctx, l.key(key)).Int64()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return count >= l.limit, nil
}

func (l *RedisLimiter) Record(ctx context.Context, key string) error {
	if l == nil || l.client == nil {
		return nil
	}
	redisKey := l.key(key)
	count, err := l.client.Incr(ctx, redisKey).Result()
	if err != nil {
		return err
	}
	if count == 1 {
		return l.client.Expire(ctx, redisKey, l.window).Err()
	}
	return nil
}

func (l *RedisLimiter) Clear(ctx context.Context, key string) error {
	if l == nil || l.client == nil {
		return nil
	}
	return l.client.Del(ctx, l.key(key)).Err()
}
