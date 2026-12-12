package spy

import (
	"sync"
	"time"
)

// CapturedRequest represents a single HTTP request intercepted by the server.
type CapturedRequest struct {
	ID             uint64              `json:"id"`
	Timestamp      time.Time           `json:"timestamp"`
	Method         string              `json:"method"`
	Path           string              `json:"path"`
	Query          string              `json:"query,omitempty"`
	RemoteAddr     string              `json:"remote_addr"`
	Headers        map[string][]string `json:"headers"`
	Body           string              `json:"body,omitempty"`
	BodyTruncated  bool                `json:"body_truncated,omitempty"`
	BodyBytes      int                 `json:"body_bytes"`
	IsJSON         bool                `json:"is_json,omitempty"`
	ResponseStatus int                 `json:"response_status"`
	DurationMs     float64             `json:"duration_ms"`
}

// Event represents a live notification sent to SSE UI subscribers.
type Event struct {
	Type    string           `json:"type"`
	Request *CapturedRequest `json:"request,omitempty"`
}

// Store keeps a bounded history of captured requests and broadcasts live events.
type Store struct {
	mu       sync.RWMutex
	capacity int
	nextID   uint64
	items    []CapturedRequest
	subs     map[chan Event]struct{}
}

// NewStore creates a Store holding up to capacity recent requests.
func NewStore(capacity int) *Store {
	if capacity <= 0 {
		capacity = 200
	}
	return &Store{
		capacity: capacity,
		items:    make([]CapturedRequest, 0, capacity),
		subs:     make(map[chan Event]struct{}),
	}
}

// Add assigns an ID, stores the request (evicting the oldest if full), and notifies subscribers.
func (s *Store) Add(req CapturedRequest) CapturedRequest {
	s.mu.Lock()
	s.nextID++
	req.ID = s.nextID
	if len(s.items) >= s.capacity {
		copy(s.items, s.items[1:])
		s.items[len(s.items)-1] = req
	} else {
		s.items = append(s.items, req)
	}
	reqCopy := req
	s.broadcastLocked(Event{Type: "request", Request: &reqCopy})
	s.mu.Unlock()
	return req
}

// List returns captured requests ordered from newest to oldest.
func (s *Store) List() []CapturedRequest {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]CapturedRequest, len(s.items))
	for i := range s.items {
		out[len(s.items)-1-i] = s.items[i]
	}
	return out
}

// Clear removes all stored requests and notifies subscribers.
func (s *Store) Clear() {
	s.mu.Lock()
	s.items = s.items[:0]
	s.broadcastLocked(Event{Type: "clear"})
	s.mu.Unlock()
}

// Subscribe registers a listener channel for real-time events and returns an unsubscribe function.
func (s *Store) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.subs, ch)
			close(ch)
			s.mu.Unlock()
		})
	}
	return ch, cancel
}

func (s *Store) broadcastLocked(ev Event) {
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
			// Drop if a subscriber is too slow so incoming traffic is never stalled.
		}
	}
}
