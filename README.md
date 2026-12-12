# webhook-spy

A lightweight Go utility for capturing local HTTP requests and mocking responses, complete with colored terminal logs and an embedded real-time Web UI. Zero external dependencies — built purely with the Go standard library.

## Features

- **Capture Everything**: Intercepts any HTTP method and path, capturing query parameters, headers, remote address, duration, and body (with automatic JSON pretty-printing).
- **Embedded Live Web UI (`/_spy/`)**: Single-file UI embedded directly into the binary (`//go:embed`) with real-time updates over Server-Sent Events (SSE), search filtering, and one-click **Copy cURL**.
- **Flexible Mock Responses**: Configure default status, headers, body, and artificial latency via CLI flags, or define route-specific rules in a JSON file (`-mocks`) with automatic hot-reloading on edits.
- **Echo Mode (`-echo`)**: Return the full captured request snapshot as JSON in the response body.
- **CORS Support (`-cors`)**: Automatically inject permissive CORS headers and handle `OPTIONS` preflight requests.

## Quick Start

Run directly with Go:

```bash
go run .
```

Or build a single standalone binary:

```bash
go build -o webhook-spy.exe .
./webhook-spy.exe -addr :8080 -mocks mocks.example.json
```

Open `http://localhost:8080/_spy/` in your browser, then send a test request:

```bash
curl -X POST "http://localhost:8080/hooks/stripe?env=dev" \
  -H "Content-Type: application/json" \
  -d '{"event":"payment_intent.succeeded","amount":4200}'
```

## CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-addr` | `:8080` | HTTP listen address for incoming requests |
| `-ui-addr` | `""` | Optional separate listen address for the Web UI (e.g. `:8081`), allowing `/_spy/*` on `-addr` to be captured too |
| `-no-ui` | `false` | Disable the embedded Web UI |
| `-status` | `200` | Default HTTP status code for mock responses |
| `-body` | `{"ok":true}` | Default response body |
| `-content-type` | `application/json; charset=utf-8` | Default `Content-Type` header |
| `-delay` | `0s` | Default artificial response delay (e.g. `250ms`) |
| `-header` | — | Extra response header in `'Key: Value'` format (repeatable) |
| `-mocks` | `""` | Path to a JSON mock rules file (hot-reloaded when modified) |
| `-echo` | `false` | Respond with the captured request details as JSON |
| `-cors` | `false` | Enable permissive CORS headers and `OPTIONS` handling |
| `-history` | `200` | Maximum number of recent requests kept in memory |
| `-max-body` | `1048576` | Maximum captured request body size in bytes (1 MiB) |
| `-headers` | `true` | Print request headers in terminal output |
| `-quiet` | `false` | Suppress terminal request logging |
| `-no-color` | `false` | Disable ANSI colors in terminal output (also respects `NO_COLOR`) |

## Mock Rules File (`-mocks`)

See [mocks.example.json](mocks.example.json) for an example configuration:

```json
[
  {
    "method": "POST",
    "path": "/hooks/stripe",
    "status": 202,
    "headers": {
      "X-Mock-Source": "webhook-spy"
    },
    "json": {
      "received": true,
      "provider": "stripe"
    }
  },
  {
    "method": "GET",
    "path": "/api/*",
    "status": 200,
    "delay_ms": 120,
    "json": {
      "items": [{ "id": 1, "name": "sample" }]
    }
  }
]
```

Rules support exact paths (`/hooks/stripe`) as well as prefix wildcards (`/api/*`). Changes to the file are picked up automatically without restarting the server.

## Tests

```bash
go test -v ./...
```
