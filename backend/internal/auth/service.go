package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

const (
	tokenIssuer   = "video-assistant"
	tokenAudience = "video-assistant-api"
	tokenLifetime = 30 * time.Minute
)

var (
	ErrInvalidCredentials = errors.New("account or password has an invalid length")
	ErrAccountExists      = errors.New("account already exists")
	ErrUnauthenticated    = errors.New("missing or invalid credentials")
)

type Token struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

type Service struct {
	repo      *Repository
	key       []byte
	parser    *jwt.Parser
	dummyHash []byte
	hashSlots chan struct{}
}

func NewService(repo *Repository, key []byte) (*Service, error) {
	dummyHash, err := bcrypt.GenerateFromPassword(make([]byte, sha256.Size), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	return &Service{
		repo: repo, key: key, dummyHash: dummyHash, hashSlots: make(chan struct{}, 4),
		parser: jwt.NewParser(jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(tokenIssuer),
			jwt.WithAudience(tokenAudience), jwt.WithExpirationRequired()),
	}, nil
}

func (s *Service) Register(ctx context.Context, account, password string) (User, error) {
	account, input, err := credentials(account, password)
	if err != nil {
		return User{}, err
	}
	release, err := s.hashSlot(ctx)
	if err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword(input[:], bcrypt.DefaultCost)
	release()
	if err != nil {
		return User{}, err
	}
	user := User{ID: uuid.NewString(), Account: account}
	err = s.repo.create(ctx, userRow{User: user, PasswordHash: string(hash), Status: "active"})
	return user, err
}

func (s *Service) Login(ctx context.Context, account, password string) (Token, error) {
	account, input, err := credentials(account, password)
	if err != nil {
		return Token{}, err
	}
	user, err := s.repo.findByAccount(ctx, account)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return Token{}, err
	}
	hash := s.dummyHash
	if user.Status == "active" {
		hash = []byte(user.PasswordHash)
	}
	release, err := s.hashSlot(ctx)
	if err != nil {
		return Token{}, err
	}
	match := bcrypt.CompareHashAndPassword(hash, input[:]) == nil
	release()
	if !match || user.Status != "active" {
		return Token{}, ErrUnauthenticated
	}
	return s.issue(user.ID, time.Now())
}

func (s *Service) issue(id string, now time.Time) (Token, error) {
	claims := jwt.RegisteredClaims{
		Issuer: tokenIssuer, Audience: jwt.ClaimStrings{tokenAudience}, Subject: id,
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(tokenLifetime)),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.key)
	return Token{AccessToken: token, TokenType: "Bearer", ExpiresIn: int(tokenLifetime.Seconds())}, err
}

func (s *Service) Authenticate(ctx context.Context, value string) (string, error) {
	var claims jwt.RegisteredClaims
	if _, err := s.parser.ParseWithClaims(value, &claims, func(*jwt.Token) (any, error) {
		return s.key, nil
	}); err != nil {
		return "", ErrUnauthenticated
	}
	id, err := uuid.Parse(claims.Subject)
	if err != nil || id.String() != claims.Subject {
		return "", ErrUnauthenticated
	}
	active, err := s.repo.active(ctx, claims.Subject)
	if err != nil {
		return "", err
	}
	if !active {
		return "", ErrUnauthenticated
	}
	return claims.Subject, nil
}

func (s *Service) hashSlot(ctx context.Context) (func(), error) {
	select {
	case s.hashSlots <- struct{}{}:
		return func() { <-s.hashSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func credentials(account, password string) (string, [sha256.Size]byte, error) {
	account = strings.TrimSpace(account)
	accountLength, passwordLength := utf8.RuneCountInString(account), utf8.RuneCountInString(password)
	if accountLength < 3 || accountLength > 191 || passwordLength < 12 || passwordLength > 128 {
		return "", [sha256.Size]byte{}, ErrInvalidCredentials
	}
	// The fixed-length input lets bcrypt cover all bytes of long UTF-8 passwords.
	return account, sha256.Sum256([]byte("video-assistant/password/v1\x00" + password)), nil
}
