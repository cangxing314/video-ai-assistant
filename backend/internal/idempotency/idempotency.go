package idempotency

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrInvalidKey = errors.New("Idempotency-Key must contain 1 to 191 printable ASCII characters")
	ErrConflict   = errors.New("idempotency key has already been used with different input")
)

type record struct {
	OwnerID       string
	Scope         string
	RequestKey    string
	RequestSHA256 string `gorm:"column:request_sha256"`
	ResourceID    string
	ExpiresAt     *time.Time
}

func Validate(key string) error {
	if len(key) == 0 || len(key) > 191 || strings.IndexFunc(key, func(r rune) bool {
		return r < '!' || r > '~'
	}) >= 0 {
		return ErrInvalidKey
	}
	return nil
}

func Digest(value []byte) string {
	digest := sha256.Sum256(value)
	return hex.EncodeToString(digest[:])
}

// LockOwner serializes an owner's idempotent writes until the transaction finishes.
func LockOwner(tx *gorm.DB, owner string) error {
	var user struct{ ID string }
	return tx.Table("users").Select("id").Where("id = ? AND status = 'active'", owner).
		Clauses(clause.Locking{Strength: "UPDATE"}).Take(&user).Error
}

func Lookup(db *gorm.DB, owner, scope, key, digest string, now time.Time) (string, error) {
	var entry record
	err := db.Table("idempotency_records").Where("owner_id = ? AND scope = ? AND request_key = ?", owner, scope, key).
		Take(&entry).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if entry.ExpiresAt != nil && !entry.ExpiresAt.After(now) {
		return "", nil
	}
	if entry.RequestSHA256 != digest {
		return "", ErrConflict
	}
	return entry.ResourceID, nil
}

func Remember(tx *gorm.DB, owner, scope, key, digest, id string, now time.Time) error {
	expires := now.Add(24 * time.Hour)
	return tx.Table("idempotency_records").Clauses(clause.OnConflict{
		DoUpdates: clause.AssignmentColumns([]string{"request_sha256", "resource_id", "expires_at"}),
	}).Create(&record{
		OwnerID: owner, Scope: scope, RequestKey: key, RequestSHA256: digest, ResourceID: id, ExpiresAt: &expires,
	}).Error
}
