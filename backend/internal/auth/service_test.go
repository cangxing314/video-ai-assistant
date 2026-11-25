package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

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
