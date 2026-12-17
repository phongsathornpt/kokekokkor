package middleware_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

func TestLoggingRecordsStatusBytesAndResetsWriterState(t *testing.T) {
	var buffer bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buffer, nil))
	handler := middleware.Logging(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/empty" {
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("hello"))
	}))

	first := httptest.NewRequest(http.MethodGet, "/created", nil)
	first.Header.Set("X-Request-ID", "req-abc")
	handler.ServeHTTP(httptest.NewRecorder(), first)

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/empty", nil))

	lines := strings.Split(strings.TrimSpace(buffer.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines = %d, want 2: %s", len(lines), buffer.String())
	}
	var firstEntry map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &firstEntry); err != nil {
		t.Fatalf("decode first log: %v", err)
	}
	if firstEntry["msg"] != "http request" || firstEntry["request_id"] != "req-abc" ||
		firstEntry["method"] != http.MethodGet || firstEntry["path"] != "/created" ||
		firstEntry["status"] != float64(http.StatusCreated) || firstEntry["bytes"] != float64(5) {
		t.Fatalf("first log entry = %#v", firstEntry)
	}
	if _, ok := firstEntry["duration"]; !ok {
		t.Fatalf("first log entry missing duration: %#v", firstEntry)
	}

	var secondEntry map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &secondEntry); err != nil {
		t.Fatalf("decode second log: %v", err)
	}
	if secondEntry["path"] != "/empty" || secondEntry["status"] != float64(http.StatusOK) || secondEntry["bytes"] != float64(0) {
		t.Fatalf("second log entry = %#v", secondEntry)
	}
}
