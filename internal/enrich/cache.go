package enrich

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	cacheVersion    = 1
	maxCacheBytes   = 16 << 20 // 16 MiB cap on cache file reads
	maxCacheEntries = 50_000
)

type cacheDoc struct {
	V       int                   `json:"v"`
	Entries map[string]cacheEntry `json:"entries"`
}

type cacheEntry struct {
	SourceURL   string    `json:"source_url"`
	ApplyURL    string    `json:"apply_url,omitempty"`
	Description string    `json:"description,omitempty"`
	NoMatch     bool      `json:"no_match,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type cacheStore struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
	dirty   bool
}

func newCacheStore() *cacheStore {
	return &cacheStore{entries: map[string]cacheEntry{}}
}

func loadCache(path string) (*cacheStore, error) {
	st := newCacheStore()
	if path == "" {
		return st, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, fmt.Errorf("enrich cache: open: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCacheBytes+1))
	if err != nil {
		return st, fmt.Errorf("enrich cache: read: %w", err)
	}
	if len(data) > maxCacheBytes {
		return st, fmt.Errorf("enrich cache: file exceeds %d bytes", maxCacheBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return st, nil
	}
	var doc cacheDoc
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return st, fmt.Errorf("enrich cache: decode: %w", err)
	}
	if doc.V != cacheVersion {
		return st, fmt.Errorf("enrich cache: unsupported version %d", doc.V)
	}
	if doc.Entries != nil {
		st.entries = doc.Entries
	}
	return st, nil
}

func (c *cacheStore) get(key posting.Key, sourceURL string) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[string(key)]
	if !ok || e.SourceURL != sourceURL {
		return cacheEntry{}, false
	}
	return e, true
}

func (c *cacheStore) put(key posting.Key, e cacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[string(key)] = e
	c.dirty = true
}

func (c *cacheStore) save(path string) error {
	if path == "" {
		return nil
	}
	c.mu.Lock()
	if !c.dirty {
		c.mu.Unlock()
		return nil
	}
	if len(c.entries) > maxCacheEntries {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(c.entries))
		for k, v := range c.entries {
			all = append(all, kv{k: k, t: v.UpdatedAt})
		}
		sort.Slice(all, func(i, j int) bool {
			if !all[i].t.Equal(all[j].t) {
				return all[i].t.Before(all[j].t)
			}
			return all[i].k < all[j].k
		})
		drop := len(all) - maxCacheEntries
		for i := 0; i < drop; i++ {
			delete(c.entries, all[i].k)
		}
	}
	doc := cacheDoc{
		V:       cacheVersion,
		Entries: make(map[string]cacheEntry, len(c.entries)),
	}
	for k, v := range c.entries {
		doc.Entries[k] = v
	}
	c.dirty = false
	c.mu.Unlock()

	data, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("enrich cache: encode: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("enrich cache: mkdir: %w", err)
		}
	}
	if err := atomicfile.Write(path, data); err != nil {
		return fmt.Errorf("enrich cache: write: %w", err)
	}
	return nil
}
