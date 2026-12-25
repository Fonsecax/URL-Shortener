package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Fonsecax/URL-Shortener/internal/shortener"
	"github.com/Fonsecax/URL-Shortener/internal/store"
)

func newTestSetup(t *testing.T) (*Handler, *store.Store) {
	t.Helper()

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(shortener.New(st), "http://sho.rt", logger, false), st
}

func newTestHandler(t *testing.T) *Handler {
	t.Helper()
	h, _ := newTestSetup(t)
	return h
}

// postLink sends a create request with an arbitrary JSON body.
func postLink(t *testing.T, handler http.Handler, body any) *httptest.ResponseRecorder {
	t.Helper()

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/links", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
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

func TestCreateAlias(t *testing.T) {
	handler := newTestHandler(t).Routes()

	rec := postLink(t, handler, map[string]any{"url": "https://example.com/portfolio", "alias": "meu-link"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp linkResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Code != "meu-link" {
		t.Fatalf("code = %q, want meu-link", resp.Code)
	}
	if resp.ShortURL != "http://sho.rt/meu-link" {
		t.Fatalf("short_url = %q", resp.ShortURL)
	}

	req := httptest.NewRequest(http.MethodGet, "/meu-link", nil)
	rrec := httptest.NewRecorder()
	handler.ServeHTTP(rrec, req)
	if rrec.Code != http.StatusMovedPermanently {
		t.Fatalf("redirect status = %d, want 301", rrec.Code)
	}
}

func TestCreateAliasConflict(t *testing.T) {
	handler := newTestHandler(t).Routes()

	if rec := postLink(t, handler, map[string]any{"url": "https://a.com", "alias": "repetido"}); rec.Code != http.StatusCreated {
		t.Fatalf("first create status = %d", rec.Code)
	}
	rec := postLink(t, handler, map[string]any{"url": "https://b.com", "alias": "repetido"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("second create status = %d, want 409", rec.Code)
	}
}

func TestCreateInvalidAlias(t *testing.T) {
	handler := newTestHandler(t).Routes()

	for _, alias := range []string{"ab", "api", "healthz", "qr", "com espaco", "a/b", "alias-muito-muito-muito-muito-longo"} {
		rec := postLink(t, handler, map[string]any{"url": "https://example.com", "alias": alias})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("alias %q: status = %d, want 400", alias, rec.Code)
		}
	}
}

func TestOneTimeLink(t *testing.T) {
	handler := newTestHandler(t).Routes()

	rec := postLink(t, handler, map[string]any{"url": "https://example.com/once", "one_time": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp linkResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.MaxClicks == nil || *resp.MaxClicks != 1 {
		t.Fatalf("max_clicks = %v, want 1", resp.MaxClicks)
	}

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/"+resp.Code, nil))
	if first.Code != http.StatusMovedPermanently {
		t.Fatalf("first redirect status = %d, want 301", first.Code)
	}

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/"+resp.Code, nil))
	if second.Code != http.StatusGone {
		t.Fatalf("second redirect status = %d, want 410", second.Code)
	}
}

func TestCreateWithExpiration(t *testing.T) {
	handler := newTestHandler(t).Routes()

	rec := postLink(t, handler, map[string]any{"url": "https://example.com/exp", "expires_in": "7d"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp linkResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.ExpiresAt == nil {
		t.Fatal("expires_at was not set")
	}
	if time.Until(*resp.ExpiresAt) < 6*24*time.Hour {
		t.Fatalf("expires_at too soon: %v", resp.ExpiresAt)
	}
}

func TestCreateInvalidExpiration(t *testing.T) {
	handler := newTestHandler(t).Routes()

	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if rec := postLink(t, handler, map[string]any{"url": "https://example.com", "expires_at": past}); rec.Code != http.StatusBadRequest {
		t.Fatalf("past expires_at: status = %d, want 400", rec.Code)
	}
	if rec := postLink(t, handler, map[string]any{"url": "https://example.com", "expires_in": "nonsense"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad expires_in: status = %d, want 400", rec.Code)
	}
}

func TestExpiredRedirect(t *testing.T) {
	handler, st := newTestSetup(t)

	past := time.Now().UTC().Add(-time.Hour)
	if err := st.Create(context.Background(), store.CreateParams{
		Code: "expired1", URL: "https://example.com", ExpiresAt: &past,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/expired1", nil)
	rec := httptest.NewRecorder()
	handler.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("status = %d, want 410", rec.Code)
	}
}

func TestQRCode(t *testing.T) {
	handler := newTestHandler(t).Routes()
	link := createLink(t, handler, "https://example.com/qr")

	req := httptest.NewRequest(http.MethodGet, "/qr/"+link.Code, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type = %q, want image/png", ct)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatal("body is not a PNG")
	}

	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/qr/naoexiste", nil))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing qr status = %d, want 404", missing.Code)
	}
}

func TestQRGenerator(t *testing.T) {
	handler := newTestHandler(t).Routes()

	body, _ := json.Marshal(map[string]string{"text": "https://example.com/qr-gen"})
	req := httptest.NewRequest(http.MethodPost, "/api/qr", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type = %q, want image/png", ct)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatal("body is not a PNG")
	}

	empty, _ := json.Marshal(map[string]string{"text": "   "})
	req2 := httptest.NewRequest(http.MethodPost, "/api/qr", bytes.NewReader(empty))
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("empty text status = %d, want 400", rec2.Code)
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
