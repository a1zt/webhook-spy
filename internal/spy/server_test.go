package spy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreRingBufferAndClear(t *testing.T) {
	store := NewStore(2)
	store.Add(CapturedRequest{Method: "GET", Path: "/1"})
	store.Add(CapturedRequest{Method: "POST", Path: "/2"})
	store.Add(CapturedRequest{Method: "PUT", Path: "/3"})

	list := store.List()
	if len(list) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(list))
	}
	if list[0].Path != "/3" || list[1].Path != "/2" {
		t.Fatalf("unexpected order: %+v", list)
	}

	store.Clear()
	if got := len(store.List()); got != 0 {
		t.Fatalf("expected empty store after Clear, got %d", got)
	}
}

func TestCaptureAndTruncation(t *testing.T) {
	var logBuf bytes.Buffer
	matcher, err := NewMockMatcher(MockResponse{
		Status:      http.StatusCreated,
		Body:        `{"saved":true}`,
		ContentType: "application/json",
		Headers:     map[string]string{"X-Test": "yes"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	store := NewStore(10)
	srv := NewServer(Config{
		MaxBodyBytes: 10,
		ShowHeaders:  true,
		LogWriter:    &logBuf,
	}, store, matcher)

	req := httptest.NewRequest(http.MethodPost, "/hooks/test?a=1&b=2", strings.NewReader(`{"hello":"world"}`))
	req.Header.Set("X-Custom", "abc")
	rec := httptest.NewRecorder()

	srv.CaptureHandler(true).ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected status 201, got %d", rec.Code)
	}
	if rec.Header().Get("X-Test") != "yes" {
		t.Fatalf("expected X-Test header, got %q", rec.Header().Get("X-Test"))
	}
	if rec.Body.String() != `{"saved":true}` {
		t.Fatalf("unexpected body: %q", rec.Body.String())
	}

	items := store.List()
	if len(items) != 1 {
		t.Fatalf("expected 1 captured item, got %d", len(items))
	}
	got := items[0]
	if got.Path != "/hooks/test" || got.Query != "a=1&b=2" {
		t.Fatalf("unexpected path/query: %s?%s", got.Path, got.Query)
	}
	if !got.BodyTruncated || got.BodyBytes != 10 {
		t.Fatalf("expected truncated 10-byte body, got truncated=%v bytes=%d", got.BodyTruncated, got.BodyBytes)
	}
	if !strings.Contains(logBuf.String(), "/hooks/test?a=1&b=2") {
		t.Fatalf("expected log output to contain path, got %q", logBuf.String())
	}
}

func TestEchoAndCORS(t *testing.T) {
	matcher, _ := NewMockMatcher(MockResponse{Status: http.StatusOK}, "")
	store := NewStore(10)
	srv := NewServer(Config{
		Echo: true,
		CORS: true,
	}, store, matcher)

	handler := srv.CaptureHandler(false)

	// Preflight OPTIONS
	optReq := httptest.NewRequest(http.MethodOptions, "/_spy", nil)
	optRec := httptest.NewRecorder()
	handler.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS, got %d", optRec.Code)
	}
	if optRec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected CORS header on OPTIONS")
	}

	// Echo POST on /_spy (since mountUI is false, it should be captured!)
	postReq := httptest.NewRequest(http.MethodPost, "/_spy", strings.NewReader(`{"ok":1}`))
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", postRec.Code)
	}
	var echoed CapturedRequest
	if err := json.Unmarshal(postRec.Body.Bytes(), &echoed); err != nil {
		t.Fatalf("failed to decode echo JSON: %v", err)
	}
	if echoed.Path != "/_spy" || !echoed.IsJSON {
		t.Fatalf("unexpected echoed payload: %+v", echoed)
	}
}

func TestMockMatcherHotReload(t *testing.T) {
	dir := t.TempDir()
	rulesPath := filepath.Join(dir, "mocks.json")

	initial := `[{"method":"GET","path":"/api/*","status":202,"json":{"v":1}}]`
	if err := os.WriteFile(rulesPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	matcher, err := NewMockMatcher(MockResponse{Status: http.StatusNotFound}, rulesPath)
	if err != nil {
		t.Fatal(err)
	}

	res1 := matcher.Match("GET", "/api/users")
	if res1.Status != http.StatusAccepted || res1.Body != `{"v":1}` {
		t.Fatalf("unexpected first match: %+v", res1)
	}

	// Ensure mtime advances reliably across filesystems
	updated := `[{"method":"GET","path":"/api/*","status":200,"json":{"v":2}}]`
	if err := os.WriteFile(rulesPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(rulesPath, future, future); err != nil {
		t.Fatal(err)
	}

	res2 := matcher.Match("GET", "/api/users")
	if res2.Status != http.StatusOK || res2.Body != `{"v":2}` {
		t.Fatalf("expected hot-reloaded rule, got: %+v", res2)
	}
}

func TestUIAndSSEEndpoints(t *testing.T) {
	matcher, _ := NewMockMatcher(MockResponse{Status: http.StatusOK, Body: "ok"}, "")
	store := NewStore(10)
	srv := NewServer(Config{}, store, matcher)
	ts := httptest.NewServer(srv.CaptureHandler(true))
	defer ts.Close()

	// Check UI HTML
	resp, err := http.Get(ts.URL + "/_spy/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected UI 200, got %d", resp.StatusCode)
	}

	// Connect SSE
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/_spy/api/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()

	reader := bufio.NewReader(sseResp.Body)
	// Read initial ": connected" line
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("expected SSE connected comment, got %q (err=%v)", line, err)
	}

	// Send a captured request
	postResp, err := http.Post(ts.URL+"/webhook/ping", "application/json", strings.NewReader(`{"ping":true}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = postResp.Body.Close()

	var sawEvent bool
	for i := 0; i < 6; i++ {
		l, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		if strings.Contains(l, "/webhook/ping") {
			sawEvent = true
			break
		}
	}
	if !sawEvent {
		t.Fatalf("expected SSE stream to deliver /webhook/ping event")
	}

	// Clear via API
	clearResp, err := http.Post(ts.URL+"/_spy/api/clear", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = clearResp.Body.Close()
	if clearResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on clear, got %d", clearResp.StatusCode)
	}
	if len(store.List()) != 0 {
		t.Fatalf("expected store cleared")
	}
}
