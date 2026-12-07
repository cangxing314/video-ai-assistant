package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestCredentialPasswordLength(t *testing.T) {
	for _, length := range []int{7, 8, 12, 128, 129} {
		_, _, err := credentials("account", strings.Repeat("🐱", length))
		if length < 8 || length > 128 {
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Errorf("%d characters: expected invalid credentials, got %v", length, err)
			}
		} else if err != nil {
			t.Errorf("%d characters: %v", length, err)
		}
	}
}

func TestLoginLimiterBlocksAndExpires(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	service := &Service{loginFails: make(map[string][]time.Time), now: func() time.Time { return now }}
	key := loginKey("Alice", []string{"127.0.0.1"})
	for i := 0; i < loginAttempts; i++ {
		if service.blocked(key) {
			t.Fatalf("attempt %d should not be blocked yet", i+1)
		}
		service.recordFailure(key)
	}
	if !service.blocked(key) {
		t.Fatal("expected the key to be blocked after the limit")
	}
	now = now.Add(loginWindow + time.Second)
	if service.blocked(key) {
		t.Fatal("expected the window to expire")
	}
	service.recordFailure(key)
	service.clearFailures(key)
	if service.blocked(key) {
		t.Fatal("a successful login must clear failures")
	}
	if loginKey("Alice", []string{"127.0.0.1"}) == loginKey("Alice", []string{"10.0.0.1"}) {
		t.Fatal("different sources must not share the same bucket")
	}
}

func TestAuthenticateRejectsExpiredAndUnexpectedSigningAlgorithm(t *testing.T) {
	key := []byte("test-signing-key-32-bytes-or-longer")
	service, err := NewService(nil, key)
	if err != nil {
		t.Fatal(err)
	}
	expired, err := service.issue(uuid.NewString(), time.Now().Add(-tokenLifetime-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.RegisteredClaims{
		Issuer: tokenIssuer, Subject: uuid.NewString(), Audience: jwt.ClaimStrings{tokenAudience},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}
	wrongAlgorithm, err := jwt.NewWithClaims(jwt.SigningMethodHS384, claims).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{expired.AccessToken, wrongAlgorithm} {
		if _, err := service.Authenticate(t.Context(), raw); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("want unauthenticated, got %v", err)
		}
	}
}
