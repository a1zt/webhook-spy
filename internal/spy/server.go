package spy

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed static/index.html
var staticFS embed.FS

// Config configures the HTTP sniffer and mock server.
type Config struct {
	ListenAddr   string
	UIAddr       string
	DisableUI    bool
	Echo         bool
	CORS         bool
	MaxBodyBytes int64
	ShowHeaders  bool
	Quiet        bool
	Color        bool
	LogWriter    io.Writer
}

// Server captures incoming HTTP traffic, logs it to the terminal,
// returns configured mock responses, and serves the live inspection UI.
type Server struct {
	cfg     Config
	store   *Store
	matcher *MockMatcher
	logMu   sync.Mutex
	out     io.Writer
}

// NewServer constructs a Server backed by store and matcher.
func NewServer(cfg Config, store *Store, matcher *MockMatcher) *Server {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 1 << 20 // 1 MiB
	}
	out := cfg.LogWriter
	if out == nil {
		out = io.Discard
	}
	return &Server{
		cfg:     cfg,
		store:   store,
		matcher: matcher,
		out:     out,
	}
}

// CaptureHandler returns the main HTTP handler.
// When mountUI is true, /_spy routes serve the built-in web UI and API.
func (s *Server) CaptureHandler(mountUI bool) http.Handler {
	uiMux := s.uiMux("/_spy")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mountUI && (r.URL.Path == "/_spy" || strings.HasPrefix(r.URL.Path, "/_spy/")) {
			uiMux.ServeHTTP(w, r)
			return
		}
		s.handleCapture(w, r)
	})
}

// UIHandler returns a standalone handler serving the web UI at /.
func (s *Server) UIHandler() http.Handler {
	return s.uiMux("")
}

func (s *Server) uiMux(prefix string) *http.ServeMux {
	mux := http.NewServeMux()
	if prefix != "" {
		mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, prefix+"/", http.StatusMovedPermanently)
		})
	}
	mux.HandleFunc(prefix+"/", s.handleUIIndex)
	mux.HandleFunc(prefix+"/api/requests", s.handleAPIRequests)
	mux.HandleFunc(prefix+"/api/clear", s.handleAPIClear)
	mux.HandleFunc(prefix+"/api/events", s.handleAPIEvents)
	mux.HandleFunc(prefix+"/api/info", s.handleAPIInfo)
	return mux
}

func (s *Server) handleCapture(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	bodyBytes, truncated := readLimitedBody(r.Body, s.cfg.MaxBodyBytes)
	_ = r.Body.Close()

	bodyStr := string(bodyBytes)
	isJSON := len(bytes.TrimSpace(bodyBytes)) > 0 && json.Valid(bodyBytes)

	headersCopy := make(map[string][]string, len(r.Header))
	for k, vals := range r.Header {
		cp := make([]string, len(vals))
		copy(cp, vals)
		headersCopy[k] = cp
	}

	if s.cfg.CORS {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS, HEAD")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		if r.Method == http.MethodOptions {
			req := CapturedRequest{
				Timestamp:      start,
				Method:         r.Method,
				Path:           r.URL.Path,
				Query:          r.URL.RawQuery,
				RemoteAddr:     r.RemoteAddr,
				Headers:        headersCopy,
				Body:           bodyStr,
				BodyTruncated:  truncated,
				BodyBytes:      len(bodyBytes),
				IsJSON:         isJSON,
				ResponseStatus: http.StatusNoContent,
				DurationMs:     float64(time.Since(start).Microseconds()) / 1000.0,
			}
			saved := s.store.Add(req)
			s.logRequest(saved)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	mock := s.matcher.Match(r.Method, r.URL.Path)
	if mock.Delay > 0 {
		select {
		case <-time.After(mock.Delay):
		case <-r.Context().Done():
			return
		}
	}

	status := mock.Status
	if status == 0 {
		status = http.StatusOK
	}

	elapsedMs := float64(time.Since(start).Microseconds()) / 1000.0
	captured := CapturedRequest{
		Timestamp:      start,
		Method:         r.Method,
		Path:           r.URL.Path,
		Query:          r.URL.RawQuery,
		RemoteAddr:     r.RemoteAddr,
		Headers:        headersCopy,
		Body:           bodyStr,
		BodyTruncated:  truncated,
		BodyBytes:      len(bodyBytes),
		IsJSON:         isJSON,
		ResponseStatus: status,
		DurationMs:     elapsedMs,
	}

	saved := s.store.Add(captured)
	s.logRequest(saved)

	for k, v := range mock.Headers {
		w.Header().Set(k, v)
	}

	if s.cfg.Echo {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(saved)
		return
	}

	if mock.ContentType != "" && w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", mock.ContentType)
	}
	w.WriteHeader(status)
	if mock.Body != "" {
		_, _ = io.WriteString(w, mock.Body)
	}
}

func (s *Server) handleUIIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/_spy/" {
		http.NotFound(w, r)
		return
	}
	data, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "UI asset missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleAPIRequests(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(s.store.List())
}

func (s *Server) handleAPIClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.store.Clear()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = io.WriteString(w, `{"cleared":true}`)
}

func (s *Server) handleAPIInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	info := map[string]any{
		"listen_addr": s.cfg.ListenAddr,
		"echo":        s.cfg.Echo,
		"cors":        s.cfg.CORS,
		"mock_rules":  s.matcher.RuleCount(),
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(info)
}

func (s *Server) handleAPIEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	events, cancel := s.store.Subscribe()
	defer cancel()

	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = io.WriteString(w, ": keepalive\n\n")
			flusher.Flush()
		case ev, open := <-events:
			if !open {
				return
			}
			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload)
			flusher.Flush()
		}
	}
}

func readLimitedBody(r io.Reader, limit int64) ([]byte, bool) {
	if r == nil {
		return nil, false
	}
	lr := io.LimitReader(r, limit+1)
	data, err := io.ReadAll(lr)
	if err != nil && len(data) == 0 {
		return nil, false
	}
	if int64(len(data)) > limit {
		return data[:limit], true
	}
	return data, false
}

func (s *Server) logRequest(req CapturedRequest) {
	if s.cfg.Quiet {
		return
	}

	var b strings.Builder
	fullPath := req.Path
	if req.Query != "" {
		fullPath += "?" + req.Query
	}

	ts := req.Timestamp.Format("15:04:05.000")
	methodStr := s.colorizeMethod(req.Method)
	statusStr := s.colorizeStatus(req.ResponseStatus)

	fmt.Fprintf(&b, "%s %s %s %s -> %s %s\n",
		s.dim(fmt.Sprintf("#%d", req.ID)),
		s.dim(ts),
		methodStr,
		fullPath,
		statusStr,
		s.dim(fmt.Sprintf("(%.2fms from %s)", req.DurationMs, req.RemoteAddr)),
	)

	if s.cfg.ShowHeaders && len(req.Headers) > 0 {
		keys := make([]string, 0, len(req.Headers))
		for k := range req.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "  %s: %s\n", s.dim(k), strings.Join(req.Headers[k], ", "))
		}
	}

	if req.BodyBytes > 0 {
		bodyOut := req.Body
		if req.IsJSON {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, []byte(req.Body), "  ", "  "); err == nil {
				bodyOut = pretty.String()
			}
		}
		fmt.Fprintf(&b, "  %s\n", bodyOut)
		if req.BodyTruncated {
			fmt.Fprintf(&b, "  %s\n", s.dim("[body truncated]"))
		}
	}

	s.logMu.Lock()
	_, _ = io.WriteString(s.out, b.String())
	s.logMu.Unlock()
}

func (s *Server) dim(text string) string {
	if !s.cfg.Color {
		return text
	}
	return "\x1b[90m" + text + "\x1b[0m"
}

func (s *Server) colorizeMethod(method string) string {
	if !s.cfg.Color {
		return method
	}
	var code string
	switch method {
	case http.MethodGet:
		code = "\x1b[36m" // cyan
	case http.MethodPost:
		code = "\x1b[32m" // green
	case http.MethodPut, http.MethodPatch:
		code = "\x1b[33m" // yellow
	case http.MethodDelete:
		code = "\x1b[31m" // red
	default:
		code = "\x1b[35m" // magenta
	}
	return code + method + "\x1b[0m"
}

func (s *Server) colorizeStatus(status int) string {
	text := fmt.Sprintf("%d", status)
	if !s.cfg.Color {
		return text
	}
	var code string
	switch {
	case status >= 500:
		code = "\x1b[31m"
	case status >= 400:
		code = "\x1b[33m"
	case status >= 300:
		code = "\x1b[36m"
	default:
		code = "\x1b[32m"
	}
	return code + text + "\x1b[0m"
}
