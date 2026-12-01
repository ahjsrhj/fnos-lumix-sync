package syncengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type ItemStatus string

const (
	StatusDiscovered  ItemStatus = "discovered"
	StatusDownloading ItemStatus = "downloading"
	StatusCompleted   ItemStatus = "completed"
	StatusFailed      ItemStatus = "failed"
)

type ItemRecord struct {
	Key              string     `json:"key"`
	CameraID         string     `json:"cameraId"`
	Slot             string     `json:"slot"`
	ImageID          string     `json:"imageId"`
	OriginalFileName string     `json:"originalFileName"`
	DateWithMS       string     `json:"dateWithMs"`
	Size             int64      `json:"size"`
	RawSize          int64      `json:"rawSize"`
	TargetPath       string     `json:"targetPath"`
	Status           ItemStatus `json:"status"`
	Attempts         int        `json:"attempts"`
	LastError        string     `json:"lastError,omitempty"`
	DiscoveredAt     time.Time  `json:"discoveredAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
	CompletedAt      *time.Time `json:"completedAt,omitempty"`
}

type stateFile struct {
	Version int                   `json:"version"`
	Items   map[string]ItemRecord `json:"items"`
}

type Store struct {
	path  string
	mu    sync.RWMutex
	items map[string]ItemRecord
}

func OpenStore(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("state path is required")
	}
	store := &Store{path: path, items: make(map[string]ItemRecord)}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	var file stateFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("decode state: %w", err)
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("unsupported state version %d", file.Version)
	}
	if file.Items != nil {
		store.items = file.Items
	}
	return store, nil
}

func (s *Store) Get(key string) (ItemRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.items[key]
	return record, ok
}

func (s *Store) List() []ItemRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]ItemRecord, 0, len(s.items))
	for _, record := range s.items {
		result = append(result, record)
	}
	return result
}

func (s *Store) Put(record ItemRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record.Key == "" {
		return errors.New("state record key is required")
	}
	if record.UpdatedAt.IsZero() {
		record.UpdatedAt = time.Now().UTC()
	}
	previous, exists := s.items[record.Key]
	s.items[record.Key] = record
	if err := s.saveLocked(); err != nil {
		if exists {
			s.items[record.Key] = previous
		} else {
			delete(s.items, record.Key)
		}
		return err
	}
	return nil
}

func (s *Store) Delete(keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := make(map[string]ItemRecord)
	for _, key := range keys {
		if prev, exists := s.items[key]; exists {
			removed[key] = prev
			delete(s.items, key)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	if err := s.saveLocked(); err != nil {
		for key, prev := range removed {
			s.items[key] = prev
		}
		return err
	}
	return nil
}

func (s *Store) saveLocked() error {
	payload, err := json.MarshalIndent(stateFile{Version: 1, Items: s.items}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(s.path), ".lumix-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create state temporary file: %w", err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("protect state temporary file: %w", err)
	}
	if _, err := temporary.Write(payload); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write state: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync state: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close state: %w", err)
	}
	if err := os.Rename(temporaryName, s.path); err != nil {
		return fmt.Errorf("replace state: %w", err)
	}
	return nil
}
