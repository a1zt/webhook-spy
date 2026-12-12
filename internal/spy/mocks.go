package spy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// MockResponse defines how the server replies to a matched request.
type MockResponse struct {
	Status      int               `json:"status"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
	JSONBody    json.RawMessage   `json:"json,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Delay       time.Duration     `json:"-"`
	DelayMs     int               `json:"delay_ms,omitempty"`
}

// MockRule matches requests by optional HTTP method and path pattern.
// Path supports exact matches ("/hooks/stripe") or prefix wildcards ("/api/*").
type MockRule struct {
	Method      string            `json:"method,omitempty"`
	Path        string            `json:"path"`
	Status      int               `json:"status"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
	JSONBody    json.RawMessage   `json:"json,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	DelayMs     int               `json:"delay_ms,omitempty"`
}

// MockMatcher resolves the response for an incoming request using optional rules
// from a JSON file (hot-reloaded on modification) and a fallback default response.
type MockMatcher struct {
	fallback MockResponse

	mu       sync.RWMutex
	filePath string
	modTime  time.Time
	rules    []MockRule
}

// NewMockMatcher creates a matcher with a default response and optional JSON rules file.
func NewMockMatcher(fallback MockResponse, filePath string) (*MockMatcher, error) {
	if fallback.Status == 0 {
		fallback.Status = http.StatusOK
	}
	m := &MockMatcher{
		fallback: fallback,
		filePath: filePath,
	}
	if filePath != "" {
		if err := m.reloadLocked(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// Match returns the MockResponse for the given method and path, reloading rules if the file changed.
func (m *MockMatcher) Match(method, path string) MockResponse {
	if m.filePath != "" {
		m.maybeReload()
	}

	m.mu.RLock()
	rules := m.rules
	m.mu.RUnlock()

	for _, r := range rules {
		if r.Method != "" && !strings.EqualFold(r.Method, method) {
			continue
		}
		if !matchPath(r.Path, path) {
			continue
		}
		status := r.Status
		if status == 0 {
			status = http.StatusOK
		}
		body := r.Body
		ct := r.ContentType
		if len(r.JSONBody) > 0 && body == "" {
			body = string(r.JSONBody)
			if ct == "" {
				ct = "application/json; charset=utf-8"
			}
		}
		return MockResponse{
			Status:      status,
			Headers:     r.Headers,
			Body:        body,
			ContentType: ct,
			Delay:       time.Duration(r.DelayMs) * time.Millisecond,
		}
	}
	return m.fallback
}

// RuleCount returns the number of loaded mock rules.
func (m *MockMatcher) RuleCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.rules)
}

func (m *MockMatcher) maybeReload() {
	info, err := os.Stat(m.filePath)
	if err != nil {
		return
	}
	m.mu.RLock()
	unchanged := !info.ModTime().After(m.modTime)
	m.mu.RUnlock()
	if unchanged {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.reloadLocked()
}

func (m *MockMatcher) reloadLocked() error {
	info, err := os.Stat(m.filePath)
	if err != nil {
		return fmt.Errorf("stat mock rules %q: %w", m.filePath, err)
	}
	data, err := os.ReadFile(m.filePath)
	if err != nil {
		return fmt.Errorf("read mock rules %q: %w", m.filePath, err)
	}
	var rules []MockRule
	if err := json.Unmarshal(data, &rules); err != nil {
		return fmt.Errorf("parse mock rules %q: %w", m.filePath, err)
	}
	m.rules = rules
	m.modTime = info.ModTime()
	return nil
}

func matchPath(pattern, path string) bool {
	if pattern == "" || pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		prefix := strings.TrimSuffix(pattern, "*")
		return strings.HasPrefix(path, prefix)
	}
	return pattern == path
}
