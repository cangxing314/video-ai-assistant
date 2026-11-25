package migrations

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"fmt"
	"regexp"
	"time"
)

//go:embed *.up.sql
var files embed.FS

const lockKey = "SHA2(CONCAT('video-assistant:', DATABASE()), 256)"

type migration struct {
	name     string
	sql      []byte
	checksum string
}

type applied struct {
	checksum string
	dirty    bool
}

func scripts() ([]migration, error) {
	entries, err := files.ReadDir(".")
	if err != nil {
		return nil, err
	}
	result := make([]migration, 0, len(entries))
	for _, entry := range entries {
		source, err := files.ReadFile(entry.Name())
		if err != nil {
			return nil, err
		}
		source = bytes.ReplaceAll(source, []byte("\r\n"), []byte("\n"))
		result = append(result, migration{entry.Name(), source, fmt.Sprintf("%x", sha256.Sum256(source))})
	}
	return result, nil
}

func Apply(ctx context.Context, db *sql.DB) error {
	all, err := scripts()
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var acquired sql.NullBool
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK("+lockKey+", 10)").Scan(&acquired); err != nil {
		return err
	}
	if !acquired.Valid || !acquired.Bool {
		return fmt.Errorf("could not acquire the database migration lock")
	}
	defer func() {
		release, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(release, "DO RELEASE_LOCK("+lockKey+")")
	}()

	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name VARCHAR(191) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
		checksum CHAR(64) CHARACTER SET ascii NOT NULL,
		dirty BOOLEAN NOT NULL
	) ENGINE=InnoDB`); err != nil {
		return err
	}
	current, err := history(ctx, conn)
	if err != nil {
		return err
	}
	if len(current) == 0 {
		existing, err := hasInitialSchema(ctx, conn, all[0])
		if err != nil {
			return err
		}
		if existing {
			initial := all[0]
			if _, err := conn.ExecContext(ctx,
				"INSERT INTO schema_migrations (name, checksum, dirty) VALUES (?, ?, FALSE)", initial.name, initial.checksum); err != nil {
				return err
			}
			current[initial.name] = applied{checksum: initial.checksum}
		}
	}
	next, err := verifyHistory(all, current)
	if err != nil {
		return err
	}
	for _, item := range all[next:] {
		// MySQL DDL commits each statement. Keep the dirty marker if any statement fails.
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO schema_migrations (name, checksum, dirty) VALUES (?, ?, TRUE)", item.name, item.checksum); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, string(item.sql)); err != nil {
			return fmt.Errorf("apply %s: %w", item.name, err)
		}
		if _, err := conn.ExecContext(ctx, "UPDATE schema_migrations SET dirty = FALSE WHERE name = ?", item.name); err != nil {
			return err
		}
	}
	return nil
}

func Check(ctx context.Context, db *sql.DB) error {
	all, err := scripts()
	if err != nil {
		return err
	}
	current, err := history(ctx, db)
	if err != nil {
		return err
	}
	next, err := verifyHistory(all, current)
	if err == nil && next != len(all) {
		return fmt.Errorf("database migration pending: %s", all[next].name)
	}
	return err
}

func verifyHistory(all []migration, current map[string]applied) (int, error) {
	next := 0
	for _, item := range all {
		entry, ok := current[item.name]
		if !ok {
			break
		}
		if entry.dirty || entry.checksum != item.checksum {
			return 0, fmt.Errorf("database migration %s is incomplete or its checksum differs", item.name)
		}
		next++
	}
	if next != len(current) {
		return 0, fmt.Errorf("database migration history contains unknown or out-of-order entries")
	}
	return next, nil
}

func history(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]applied, error) {
	rows, err := db.QueryContext(ctx, "SELECT name, checksum, dirty FROM schema_migrations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]applied)
	for rows.Next() {
		var name string
		var item applied
		if err := rows.Scan(&name, &item.checksum, &item.dirty); err != nil {
			return nil, err
		}
		result[name] = item
	}
	return result, rows.Err()
}

func hasInitialSchema(ctx context.Context, conn *sql.Conn, initial migration) (bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = DATABASE() AND table_name <> 'schema_migrations'`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	expected := make(map[string]bool)
	for _, match := range regexp.MustCompile(`(?m)^CREATE TABLE ([a-z_]+)\s*\(`).FindAllSubmatch(initial.sql, -1) {
		expected[string(match[1])] = true
	}
	count := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if !expected[name] {
			return false, fmt.Errorf("untracked schema contains a table outside the initial migration")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if count != 0 && count != len(expected) {
		return false, fmt.Errorf("untracked schema contains only part of the initial migration")
	}
	return count != 0, nil
}
