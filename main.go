package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"webhook-spy/internal/spy"
)

type headerFlags []string

func (h *headerFlags) String() string {
	return strings.Join(*h, ", ")
}

func (h *headerFlags) Set(value string) error {
	*h = append(*h, value)
	return nil
}

func main() {
	var (
		addr        = flag.String("addr", ":8080", "HTTP listen address for incoming requests")
		uiAddr      = flag.String("ui-addr", "", "Optional separate listen address for the web UI (e.g. :8081)")
		noUI        = flag.Bool("no-ui", false, "Disable the embedded web UI")
		status      = flag.Int("status", http.StatusOK, "Default HTTP status code for mock responses")
		body        = flag.String("body", `{"ok":true}`, "Default response body")
		contentType = flag.String("content-type", "application/json; charset=utf-8", "Default Content-Type header")
		delay       = flag.Duration("delay", 0, "Default artificial response delay (e.g. 250ms)")
		mocksFile   = flag.String("mocks", "", "Path to JSON mock rules file (hot-reloaded on changes)")
		echo        = flag.Bool("echo", false, "Respond with captured request details as JSON")
		cors        = flag.Bool("cors", false, "Add permissive CORS headers and handle OPTIONS preflight")
		history     = flag.Int("history", 200, "Max number of recent requests kept in memory")
		maxBody     = flag.Int64("max-body", 1<<20, "Max captured request body size in bytes")
		showHeaders = flag.Bool("headers", true, "Print request headers in terminal output")
		quiet       = flag.Bool("quiet", false, "Suppress terminal request logging")
		noColor     = flag.Bool("no-color", false, "Disable ANSI colors in terminal output")
	)
	var extraHeaders headerFlags
	flag.Var(&extraHeaders, "header", "Extra response header in 'Key: Value' format (repeatable)")
	flag.Parse()

	parsedHeaders := make(map[string]string, len(extraHeaders))
	for _, raw := range extraHeaders {
		k, v, ok := strings.Cut(raw, ":")
		if !ok {
			fmt.Fprintf(os.Stderr, "invalid -header %q (expected 'Key: Value')\n", raw)
			os.Exit(2)
		}
		parsedHeaders[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}

	matcher, err := spy.NewMockMatcher(spy.MockResponse{
		Status:      *status,
		Headers:     parsedHeaders,
		Body:        *body,
		ContentType: *contentType,
		Delay:       *delay,
	}, *mocksFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load mock rules: %v\n", err)
		os.Exit(1)
	}

	useColor := !*noColor && os.Getenv("NO_COLOR") == ""

	store := spy.NewStore(*history)
	srv := spy.NewServer(spy.Config{
		ListenAddr:   *addr,
		UIAddr:       *uiAddr,
		DisableUI:    *noUI,
		Echo:         *echo,
		CORS:         *cors,
		MaxBodyBytes: *maxBody,
		ShowHeaders:  *showHeaders,
		Quiet:        *quiet,
		Color:        useColor,
		LogWriter:    os.Stdout,
	}, store, matcher)

	mountUIOnMain := !*noUI && *uiAddr == ""

	mainLn, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to listen on %s: %v\n", *addr, err)
		os.Exit(1)
	}

	mainHTTP := &http.Server{
		Handler:           srv.CaptureHandler(mountUIOnMain),
		ReadHeaderTimeout: 10 * time.Second,
	}

	var uiHTTP *http.Server
	var uiLn net.Listener
	if !*noUI && *uiAddr != "" {
		uiLn, err = net.Listen("tcp", *uiAddr)
		if err != nil {
			_ = mainLn.Close()
			fmt.Fprintf(os.Stderr, "failed to listen for UI on %s: %v\n", *uiAddr, err)
			os.Exit(1)
		}
		uiHTTP = &http.Server{
			Handler:           srv.UIHandler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	printBanner(mainLn.Addr().String(), uiLn, mountUIOnMain, *mocksFile, matcher.RuleCount(), *echo)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 2)
	go func() {
		if err := mainHTTP.Serve(mainLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if uiHTTP != nil {
		go func() {
			if err := uiHTTP.Serve(uiLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	select {
	case <-ctx.Done():
		fmt.Println("\nShutting down...")
	case err := <-errCh:
		fmt.Fprintf(os.Stderr, "server error: %v\n", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = mainHTTP.Shutdown(shutdownCtx)
	if uiHTTP != nil {
		_ = uiHTTP.Shutdown(shutdownCtx)
	}
}

func printBanner(mainAddr string, uiLn net.Listener, mountUIOnMain bool, mocksFile string, rules int, echo bool) {
	displayHost := formatDisplayAddr(mainAddr)
	fmt.Printf("webhook-spy listening on http://%s\n", displayHost)
	if mountUIOnMain {
		fmt.Printf("Live Web UI:           http://%s/_spy/\n", displayHost)
	} else if uiLn != nil {
		fmt.Printf("Live Web UI:           http://%s/\n", formatDisplayAddr(uiLn.Addr().String()))
	}
	if mocksFile != "" {
		fmt.Printf("Mock rules:            %s (%d rules, hot-reload enabled)\n", mocksFile, rules)
	}
	if echo {
		fmt.Println("Mode:                  echo (returning captured request JSON)")
	}
	fmt.Println("Press Ctrl+C to stop.")
	fmt.Println()
}

func formatDisplayAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}
