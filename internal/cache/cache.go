// Package cache stores karl's cached resources — remote specifications — on
// disk under the XDG cache directory (see the XDG base directory
// specification). Entries are keyed by resource URL and are considered fresh
// for the TTL supplied by the caller (an API's cacheTTL, defaulting to 3600
// seconds; see karl/internal/config): karl reuses a fresh entry instead of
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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
// stored no more than ttl ago. It returns nil bytes (and a nil error) when
// there is no fresh entry, including when the cache directory cannot be
// located, in which case caching is simply unavailable. An error is returned
// only when a fresh entry exists but cannot be read.
func Get(key string, ttl time.Duration) ([]byte, error) {
	p, err := Path(key)
	if err != nil {
		return nil, nil
	}
	info, err := os.Stat(p)
	if err != nil {
		return nil, nil
	}
	if time.Since(info.ModTime()) >= ttl {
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
	return writeFileAtomic(filepath.Dir(p), fileName(key)+".tmp-*", data, p)
}

// writeFileAtomic writes data to path via a temporary file in dir, then
// renames it into place, so concurrent karl processes never observe a
// partially written file. It creates dir when needed.
func writeFileAtomic(dir, pattern string, data []byte, path string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating cache directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return fmt.Errorf("creating temporary cache file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("writing cache file %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("writing cache file %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("storing cache file %s: %w", path, err)
	}
	return nil
}

// Meta holds the HTTP validators for a cached entry: the ETag and
// Last-Modified headers of the response that produced it. Validators are
// stored in a sidecar file next to the entry (see metaPath) and are sent as
// conditional request headers on later fetches, so a server can answer
// 304 Not Modified and karl reuses the cached bytes.
type Meta struct {
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
}

// metaPath returns the sidecar file path for key: the entry's cache file
// path with a ".meta.json" suffix.
func metaPath(key string) (string, error) {
	p, err := Path(key)
	if err != nil {
		return "", err
	}
	return p + ".meta.json", nil
}

// GetMeta returns the HTTP validators stored for key. It returns the zero Meta
// and a nil error when no validators are stored — including when the cache
// directory cannot be located or the sidecar is corrupt, in which case
// validators are simply unavailable and fetches are unconditional.
func GetMeta(key string) (Meta, error) {
	p, err := metaPath(key)
	if err != nil {
		return Meta{}, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Meta{}, nil
		}
		return Meta{}, err
	}
	var meta Meta
	if err := json.Unmarshal(data, &meta); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

// PutWithMeta stores data and its HTTP validators in the cache for key,
// replacing any existing entry. When meta is the zero value, any validators
// stored for key are removed so later fetches are unconditional.
func PutWithMeta(key string, data []byte, meta Meta) error {
	if err := Put(key, data); err != nil {
		return err
	}
	p, err := metaPath(key)
	if err != nil {
		return nil
	}
	if meta == (Meta{}) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Dir(p), fileName(key)+".meta.tmp-*", encoded, p)
}

// Touch refreshes the modification time of key's cache entry so it is fresh
// again for another TTL. It returns an error when no entry exists (e.g. the
// cache directory was cleared), in which case callers fall back to fetching
// the resource in full.
func Touch(key string) error {
	p, err := Path(key)
	if err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(p, now, now); err != nil {
		return fmt.Errorf("refreshing cache file %s: %w", p, err)
	}
	return nil
}
