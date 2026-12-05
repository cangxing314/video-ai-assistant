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
