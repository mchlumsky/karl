// Package cache stores karl's cached resources — remote specifications — on
// disk under the XDG cache directory (see the XDG base directory
// specification). Entries are keyed by resource URL and are considered fresh
// for a hardcoded TTL (see TTL): karl reuses a fresh entry instead of
// fetching the resource again.
//
// Windows is unsupported and ignored: the XDG base directories are a
// freedesktop.org convention with no Windows equivalent, and karl provides
// none. When the cache directory cannot be located, caching is simply
// unavailable and every resource is fetched anew.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// EnvXDGCacheHome names the environment variable that locates the user cache
// directory (see the XDG base directory specification).
const EnvXDGCacheHome = "XDG_CACHE_HOME"

// CacheDir is the name of karl's directory within the XDG cache directory.
const CacheDir = "karl"

// TTL is how long a cache entry is considered fresh. It is hardcoded to 3600
// seconds (one hour): a cached resource is reused for an hour after it was
// stored, after which karl fetches it again.
const TTL = 3600 * time.Second

// Dir returns the directory holding karl's cache: $XDG_CACHE_HOME/karl when
// XDG_CACHE_HOME is set, otherwise ~/.cache/karl (the XDG default). It
// returns an error when XDG_CACHE_HOME is unset and the user's home directory
// cannot be determined; callers treat that as caching being unavailable.
func Dir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(EnvXDGCacheHome)); dir != "" {
		return filepath.Join(dir, CacheDir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locating the home directory: %w", err)
	}
	return filepath.Join(home, ".cache", CacheDir), nil
}

// Path returns the cache file path for key.
func Path(key string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, fileName(key)), nil
}

// fileName maps a cache key (a resource URL) to a cache file name: the hex
// SHA-256 of the key. Hashing keeps file names short, free of characters that
// are unsafe in file names, and free of collisions between distinct URLs.
func fileName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// Get returns the cached bytes for key when a fresh cache entry exists — one
// stored no more than TTL ago. It returns nil bytes (and a nil error) when
// there is no fresh entry, including when the cache directory cannot be
// located, in which case caching is simply unavailable. An error is returned
// only when a fresh entry exists but cannot be read.
func Get(key string) ([]byte, error) {
	p, err := Path(key)
	if err != nil {
		return nil, nil
	}
	info, err := os.Stat(p)
	if err != nil {
		return nil, nil
	}
	if time.Since(info.ModTime()) >= TTL {
		return nil, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// Put stores data in the cache for key, replacing any existing entry. The
// entry is written to a temporary file and renamed into place, so concurrent
// karl processes never observe a partially written cache entry. Put creates
// the cache directory when needed.
func Put(key string, data []byte) error {
	p, err := Path(key)
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating cache directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, fileName(key)+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating temporary cache file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("writing cache file %s: %w", p, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("writing cache file %s: %w", p, err)
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("storing cache file %s: %w", p, err)
	}
	return nil
}
