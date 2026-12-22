package cache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDirUsesXDGCacheHome(t *testing.T) {
	t.Setenv(EnvXDGCacheHome, "/xdg-cache")
	t.Setenv("HOME", "/ignored-home")

	dir, err := Dir()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := filepath.Join("/xdg-cache", CacheDir)
	if dir != want {
		t.Errorf("Dir() = %q, want %q", dir, want)
	}
}

func TestDirFallsBackToHomeWhenXDGCacheHomeUnset(t *testing.T) {
	t.Setenv(EnvXDGCacheHome, "")
	t.Setenv("HOME", "/home/testuser")

	dir, err := Dir()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := filepath.Join("/home/testuser", ".cache", CacheDir)
	if dir != want {
		t.Errorf("Dir() = %q, want %q", dir, want)
	}
}

func TestDirErrorsWithoutXDGCacheHomeOrHome(t *testing.T) {
	t.Setenv(EnvXDGCacheHome, "")
	t.Setenv("HOME", "")

	if _, err := Dir(); err == nil {
		t.Fatal("expected an error when no cache directory can be located")
	}
}

func TestGetPutRoundTrip(t *testing.T) {
	t.Setenv(EnvXDGCacheHome, t.TempDir())

	key := "https://example.com/openapi.yaml"
	data := []byte("openapi: 3.0.0")
	if err := Put(key, data); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, err := Get(key, time.Hour)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != string(data) {
		t.Errorf("Get() = %q, want %q", got, data)
	}

	// A key that was never stored is a miss, not an error.
	got, err = Get("https://example.com/other.yaml", time.Hour)
	if err != nil {
		t.Fatalf("Get for an unknown key: %v", err)
	}
	if got != nil {
		t.Errorf("Get for an unknown key = %q, want nil", got)
	}

	// Put replaces an existing entry.
	if err := Put(key, []byte("updated")); err != nil {
		t.Fatalf("Put (replace): %v", err)
	}
	got, err = Get(key, time.Hour)
	if err != nil {
		t.Fatalf("Get after replace: %v", err)
	}
	if string(got) != "updated" {
		t.Errorf("Get after replace = %q, want %q", got, "updated")
	}
}

func TestPutCreatesCacheDirectory(t *testing.T) {
	// Point the cache at a directory that does not exist yet.
	t.Setenv(EnvXDGCacheHome, filepath.Join(t.TempDir(), "missing"))

	if err := Put("https://example.com/openapi.yaml", []byte("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := Get("https://example.com/openapi.yaml", time.Hour)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != "data" {
		t.Errorf("Get() = %q, want %q", got, "data")
	}
}

func TestGetUsesSuppliedTTL(t *testing.T) {
	t.Setenv(EnvXDGCacheHome, t.TempDir())

	key := "https://example.com/openapi.yaml"
	if err := Put(key, []byte("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Age the entry two hours into the past.
	p, err := Path(key)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(p, past, past); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// A TTL shorter than the entry's age reports a miss; a longer one does not.
	if got, err := Get(key, time.Hour); err != nil || got != nil {
		t.Errorf("Get with a short TTL = %q, %v; want nil, nil", got, err)
	}
	got, err := Get(key, 3*time.Hour)
	if err != nil {
		t.Fatalf("Get with a long TTL: %v", err)
	}
	if string(got) != "data" {
		t.Errorf("Get with a long TTL = %q, want %q", got, "data")
	}
}

func TestGetReturnsNilWhenEntryIsStale(t *testing.T) {
	t.Setenv(EnvXDGCacheHome, t.TempDir())

	key := "https://example.com/openapi.yaml"
	if err := Put(key, []byte("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Age the entry past the TTL.
	p, err := Path(key)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(p, past, past); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	got, err := Get(key, time.Hour)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Errorf("Get for a stale entry = %q, want nil", got)
	}
}

func TestGetReturnsNilWhenCacheDirectoryIsUnusable(t *testing.T) {
	// No XDG_CACHE_HOME and no home directory: caching is unavailable, but a
	// miss must not be an error.
	t.Setenv(EnvXDGCacheHome, "")
	t.Setenv("HOME", "")

	got, err := Get("https://example.com/openapi.yaml", time.Hour)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Errorf("Get() = %q, want nil", got)
	}
}

func TestPathUsesKeyHash(t *testing.T) {
	t.Setenv(EnvXDGCacheHome, "/xdg-cache")

	key := "https://example.com/openapi.yaml"
	p, err := Path(key)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	name := filepath.Base(p)
	if len(name) != 64 || strings.TrimLeft(name, "0123456789abcdef") != "" {
		t.Errorf("cache file name %q is not a hex SHA-256", name)
	}

	// Distinct keys map to distinct file names.
	other, err := Path(key + "2")
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if other == p {
		t.Errorf("distinct keys map to the same cache file %q", p)
	}
}
