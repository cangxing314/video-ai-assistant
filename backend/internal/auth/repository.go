package auth

import (
	"context"
	"errors"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

type User struct {
	ID      string `json:"id"`
	Account string `json:"account"`
}

type userRow struct {
	User
	PasswordHash string
	Status       string
}

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) create(ctx context.Context, row userRow) error {
	err := r.db.WithContext(ctx).Table("users").Create(&row).Error
	var duplicate *mysql.MySQLError
	if errors.As(err, &duplicate) && duplicate.Number == 1062 {
		return ErrAccountExists
	}
	return err
}

func (r *Repository) findByAccount(ctx context.Context, account string) (userRow, error) {
	var row userRow
	err := r.db.WithContext(ctx).Table("users").Where("account = ?", account).Take(&row).Error
	return row, err
}

func (r *Repository) active(ctx context.Context, id string) (bool, error) {
	var row User
	err := r.db.WithContext(ctx).Table("users").Select("id").Where("id = ? AND status = ?", id, "active").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}
