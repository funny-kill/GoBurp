package main

import (
	"sync"
	"time"
)

// HistEntry 一条请求/响应记录
type HistEntry struct {
	ID       int64  `json:"id"`
	Time     string `json:"time"`
	Source   string `json:"source"`
	Method   string `json:"method"`
	URL      string `json:"url"`
	Host     string `json:"host"`
	Scheme   string `json:"scheme"`
	Status   int    `json:"status"`
	Mime     string `json:"mime"`
	Length   int    `json:"length"`
	Duration int64  `json:"duration"`
	Note     string `json:"note"`

	ReqRaw   []byte `json:"-"`
	RespRaw  []byte `json:"-"`
	RespBody []byte `json:"-"`
}

type Store struct {
	mu      sync.RWMutex
	entries []*HistEntry
	nextID  int64
	max     int
}

func NewStore(max int) *Store {
	return &Store{max: max, nextID: 1}
}

const maxStoredBytes = 4 << 20 // 单条记录最多保存 4MB，防止内存膨胀

func trunc(b []byte) []byte {
	if len(b) <= maxStoredBytes {
		return b
	}
	out := make([]byte, maxStoredBytes)
	copy(out, b[:maxStoredBytes])
	return out
}

func (s *Store) Add(e *HistEntry) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addLocked(e)
}

// addLocked 与 Add 相同，但要求调用方已持有 s.mu 写锁
func (s *Store) addLocked(e *HistEntry) int64 {
	e.ReqRaw = trunc(e.ReqRaw)
	e.RespRaw = trunc(e.RespRaw)
	e.RespBody = trunc(e.RespBody)
	e.ID = s.nextID
	s.nextID++
	if e.Time == "" {
		e.Time = time.Now().Format("15:04:05")
	}
	s.entries = append(s.entries, e)
	if len(s.entries) > s.max {
		s.entries = s.entries[len(s.entries)-s.max:]
	}
	return e.ID
}

func (s *Store) List() []*HistEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*HistEntry, len(s.entries))
	copy(out, s.entries)
	// 倒序：最新的在前
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func (s *Store) Get(id int64) *HistEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if e.ID == id {
			return e
		}
	}
	return nil
}

func (s *Store) Clear() {
	s.mu.Lock()
	s.entries = nil
	s.mu.Unlock()
}

func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}
