package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Fonsecax/URL-Shortener/internal/shortener"
	"github.com/Fonsecax/URL-Shortener/internal/store"
)

func newTestHandler(t *testing.T) *Handler {
	t.Helper()

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(shortener.New(st), "http://sho.rt", logger, false)
}

func createLink(t *testing.T, handler http.Handler, target string) linkResponse {
	t.Helper()

	body, err := json.Marshal(createLinkRequest{URL: target})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/links", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var response linkResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return response
}

func TestCreateAndRedirect(t *testing.T) {
	handler := newTestHandler(t).Routes()
	link := createLink(t, handler, "https://example.com/path?q=1")

	if link.Code == "" {
		t.Fatal("empty code")
	}
	if want := "http://sho.rt/" + link.Code; link.ShortURL != want {
		t.Fatalf("short_url = %q, want %q", link.ShortURL, want)
	}

	req := httptest.NewRequest(http.MethodGet, "/"+link.Code, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("redirect status = %d, want %d", rec.Code, http.StatusMovedPermanently)
	}
	if location := rec.Header().Get("Location"); location != "https://example.com/path?q=1" {
		t.Fatalf("location = %q", location)
	}

	stats := getStats(t, handler, link.Code)
	if stats.Clicks != 1 {
		t.Fatalf("clicks = %d, want 1", stats.Clicks)
	}
}

func TestCreateInvalidURL(t *testing.T) {
	handler := newTestHandler(t).Routes()

	for _, target := range []string{"", "not-a-url", "ftp://example.com", "javascript:alert(1)"} {
		body, _ := json.Marshal(createLinkRequest{URL: target})
		req := httptest.NewRequest(http.MethodPost, "/api/links", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("url %q: status = %d, want 400", target, rec.Code)
		}
	}
}

func TestCreateRejectsUserinfo(t *testing.T) {
	handler := newTestHandler(t).Routes()

	for _, target := range []string{
		"http://user:pass@example.com",
		"https://alice:secret@example.com/path",
	} {
		body, _ := json.Marshal(createLinkRequest{URL: target})
		req := httptest.NewRequest(http.MethodPost, "/api/links", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("url %q: status = %d, want 400", target, rec.Code)
		}
	}
}

func TestRedirectSQLInjectionCode(t *testing.T) {
	handler := newTestHandler(t).Routes()

	// A malicious code must never reach the SQL text: it is passed as a bound
	// parameter, so it can only result in a not-found, never a query change.
	for _, code := range []string{
		`'OR'1'='1`,
		`1';DROP-TABLE-links;--`,
		`x')UNION(SELECT(code,url,created_at,clicks)FROM(links));--`,
	} {
		req := httptest.NewRequest(http.MethodGet, "/"+code, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("code %q: status = %d, want 404", code, rec.Code)
		}
	}
}

func TestClientIP(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("trust proxy", func(t *testing.T) {
		h := New(shortener.New(st), "http://sho.rt", logger, true)

		tests := []struct {
			name   string
			xff    string
			xri    string
			remote string
			want   string
		}{
			{"xff single", "203.0.113.7", "", "10.0.0.1:1234", "203.0.113.7"},
			{"xff chain", "203.0.113.7, 10.0.0.5", "", "10.0.0.1:1234", "203.0.113.7"},
			{"x-real-ip", "", "198.51.100.9", "10.0.0.1:1234", "198.51.100.9"},
			{"fallback remote", "", "", "10.0.0.1:1234", "10.0.0.1"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
				req.RemoteAddr = tt.remote
				if tt.xff != "" {
					req.Header.Set("X-Forwarded-For", tt.xff)
				}
				if tt.xri != "" {
					req.Header.Set("X-Real-IP", tt.xri)
				}
				if got := h.clientIP(req); got != tt.want {
					t.Fatalf("clientIP = %q, want %q", got, tt.want)
				}
			})
		}
	})

	t.Run("no trust ignores forwarded headers", func(t *testing.T) {
		h := New(shortener.New(st), "http://sho.rt", logger, false)

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.RemoteAddr = "10.0.0.1:1234"
		req.Header.Set("X-Forwarded-For", "203.0.113.7")
		req.Header.Set("X-Real-IP", "198.51.100.9")

		if got := h.clientIP(req); got != "10.0.0.1" {
			t.Fatalf("clientIP = %q, want 10.0.0.1", got)
		}
	})
}

func TestLandingPage(t *testing.T) {
	handler := newTestHandler(t).Routes()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content-type = %q, want text/html", ct)
	}
	if !strings.Contains(rec.Body.String(), "Encurtar") {
		t.Fatal("landing page body is missing expected content")
	}
}

func TestRedirectNotFound(t *testing.T) {
	handler := newTestHandler(t).Routes()

	req := httptest.NewRequest(http.MethodGet, "/missing", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestStatsNotFound(t *testing.T) {
	handler := newTestHandler(t).Routes()

	req := httptest.NewRequest(http.MethodGet, "/api/links/missing", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestRateLimit(t *testing.T) {
	handler := newTestHandler(t).Routes()

	for i := 0; i < 10; i++ {
		createLink(t, handler, "https://example.com")
	}

	body, _ := json.Marshal(createLinkRequest{URL: "https://example.com"})
	req := httptest.NewRequest(http.MethodPost, "/api/links", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
}

func TestConcurrentRedirects(t *testing.T) {
	handler := newTestHandler(t).Routes()
	link := createLink(t, handler, "https://example.com")

	const redirects = 50
	var wg sync.WaitGroup
	wg.Add(redirects)

	for i := 0; i < redirects; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/"+link.Code, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMovedPermanently {
				t.Errorf("status = %d, want 301", rec.Code)
			}
		}()
	}
	wg.Wait()

	stats := getStats(t, handler, link.Code)
	if stats.Clicks != redirects {
		t.Fatalf("clicks = %d, want %d", stats.Clicks, redirects)
	}
}

func getStats(t *testing.T, handler http.Handler, code string) linkResponse {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/api/links/"+code, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("stats status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var response linkResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	return response
}
