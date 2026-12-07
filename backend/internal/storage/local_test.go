package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishFallsBackWhenHardLinkIsUnavailable(t *testing.T) {
	original := linkFile
	linkFile = func(string, string) error { return errors.New("link unsupported") }
	t.Cleanup(func() { linkFile = original })

	dir := t.TempDir()
	from := filepath.Join(dir, "source")
	to := filepath.Join(dir, "target")
	if err := os.WriteFile(from, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Publish(from, to); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(to)
	if err != nil || string(got) != "payload" {
		t.Fatalf("published content = %q, %v", got, err)
	}
	if _, err := os.Stat(from); err != nil {
		t.Fatalf("source must remain after the fallback publish: %v", err)
	}
}

func TestPublishKeepsExistingTarget(t *testing.T) {
	original := linkFile
	linkFile = func(string, string) error { return errors.New("link unsupported") }
	t.Cleanup(func() { linkFile = original })

	dir := t.TempDir()
	from := filepath.Join(dir, "source")
	to := filepath.Join(dir, "target")
	if err := os.WriteFile(from, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Publish(from, to); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(to)
	if err != nil || string(got) != "existing" {
		t.Fatalf("existing target was replaced: %q, %v", got, err)
	}
}

func TestPublishExclusiveReportsExistingTarget(t *testing.T) {
	original := linkFile
	linkFile = func(string, string) error { return errors.New("link unsupported") }
	t.Cleanup(func() { linkFile = original })

	dir := t.TempDir()
	from := filepath.Join(dir, "source")
	to := filepath.Join(dir, "target")
	if err := os.WriteFile(from, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PublishExclusive(from, to); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing target error = %v, want os.ErrExist", err)
	}
	got, err := os.ReadFile(to)
	if err != nil || string(got) != "existing" {
		t.Fatalf("existing target was replaced: %q, %v", got, err)
	}
}

func TestPublishExclusiveFallsBackWhenHardLinkIsUnavailable(t *testing.T) {
	original := linkFile
	linkFile = func(string, string) error { return errors.New("link unsupported") }
	t.Cleanup(func() { linkFile = original })

	dir := t.TempDir()
	from := filepath.Join(dir, "source")
	to := filepath.Join(dir, "target")
	if err := os.WriteFile(from, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PublishExclusive(from, to); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(to)
	if err != nil || string(got) != "payload" {
		t.Fatalf("published content = %q, %v", got, err)
	}
	if _, err := os.Stat(from); err != nil {
		t.Fatalf("source must remain after the fallback publish: %v", err)
	}
}
