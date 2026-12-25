package httpapi

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/Fonsecax/URL-Shortener/internal/shortener"
	"github.com/Fonsecax/URL-Shortener/internal/store"
)

//go:embed assets/index.html
var landingPage []byte

type Handler struct {
	service    *shortener.Service
	baseURL    string
	logger     *slog.Logger
	limiter    *rateLimiter
	qrLimiter  *rateLimiter
	trustProxy bool
}

func New(service *shortener.Service, baseURL string, logger *slog.Logger, trustProxy bool) *Handler {
	return &Handler{
		service:    service,
		baseURL:    strings.TrimRight(baseURL, "/"),
		logger:     logger,
		limiter:    newRateLimiter(10, time.Minute),
		qrLimiter:  newRateLimiter(30, time.Minute),
		trustProxy: trustProxy,
	}
}

func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", h.landing)
	mux.HandleFunc("GET /healthz", h.health)
	mux.HandleFunc("POST /api/links", h.createLink)
	mux.HandleFunc("GET /api/links/{code}", h.linkStats)
	mux.HandleFunc("GET /qr/{code}", h.qr)
	mux.HandleFunc("POST /api/qr", h.qrText)
	mux.HandleFunc("GET /{code}", h.redirect)
	return mux
}

func (h *Handler) landing(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(landingPage)
}

type createLinkRequest struct {
	URL       string `json:"url"`
	Alias     string `json:"alias"`
	ExpiresIn string `json:"expires_in"`
	ExpiresAt string `json:"expires_at"`
	OneTime   bool   `json:"one_time"`
	MaxClicks *int64 `json:"max_clicks"`
}

type qrRequest struct {
	Text string `json:"text"`
}

type linkResponse struct {
	Code      string     `json:"code"`
	URL       string     `json:"url"`
	ShortURL  string     `json:"short_url"`
	QRURL     string     `json:"qr_url"`
	Clicks    int64      `json:"clicks"`
	MaxClicks *int64     `json:"max_clicks,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Expired   bool       `json:"expired,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) createLink(w http.ResponseWriter, r *http.Request) {
	if !h.limiter.allow(h.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}

	var req createLinkRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	opts, err := buildCreateOptions(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	link, err := h.service.Shorten(r.Context(), req.URL, opts)
	switch {
	case errors.Is(err, shortener.ErrInvalidURL),
		errors.Is(err, shortener.ErrInvalidAlias),
		errors.Is(err, shortener.ErrInvalidExpiration),
		errors.Is(err, shortener.ErrInvalidMaxClicks):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, shortener.ErrAliasTaken):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		h.logger.Error("shorten failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	w.Header().Set("Location", "/api/links/"+link.Code)
	writeJSON(w, http.StatusCreated, h.toResponse(link))
}

func buildCreateOptions(req createLinkRequest) (shortener.CreateOptions, error) {
	opts := shortener.CreateOptions{Alias: strings.TrimSpace(req.Alias)}

	switch {
	case req.ExpiresAt != "":
		t, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			return opts, errors.New("expires_at deve estar no formato RFC3339 (ex.: 2026-12-31T23:59:59Z)")
		}
		opts.ExpiresAt = &t
	case req.ExpiresIn != "":
		d, err := parseTTL(req.ExpiresIn)
		if err != nil {
			return opts, errors.New("expires_in deve ser uma duração como 1h, 24h ou 7d")
		}
		t := time.Now().UTC().Add(d)
		opts.ExpiresAt = &t
	}

	if req.OneTime {
		one := int64(1)
		opts.MaxClicks = &one
	} else if req.MaxClicks != nil {
		opts.MaxClicks = req.MaxClicks
	}

	return opts, nil
}

// parseTTL accepts Go durations ("1h", "24h") and a day suffix ("7d").
func parseTTL(s string) (time.Duration, error) {
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil {
			return 0, err
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

func (h *Handler) redirect(w http.ResponseWriter, r *http.Request) {
	link, err := h.service.Resolve(r.Context(), r.PathValue("code"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, store.ErrExpired):
		writeGone(w, "Link expirado")
		return
	case errors.Is(err, store.ErrExhausted):
		writeGone(w, "Link de uso único já utilizado")
		return
	case err != nil:
		h.logger.Error("resolve failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	http.Redirect(w, r, link.URL, http.StatusMovedPermanently)
}

func (h *Handler) qr(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	if _, err := h.service.Stats(r.Context(), code); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.logger.Error("qr stats failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	png, err := qrcode.Encode(h.baseURL+"/"+code, qrcode.Medium, 256)
	if err != nil {
		h.logger.Error("qr encode failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(png)
}

// qrText generates a QR code (PNG) for arbitrary text, used by the landing
// page's standalone QR generator.
func (h *Handler) qrText(w http.ResponseWriter, r *http.Request) {
	if !h.qrLimiter.allow(h.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}

	var req qrRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	text := strings.TrimSpace(req.Text)
	if text == "" || len(text) > 1024 {
		writeError(w, http.StatusBadRequest, "text deve ter entre 1 e 1024 caracteres")
		return
	}

	png, err := qrcode.Encode(text, qrcode.Medium, 256)
	if err != nil {
		h.logger.Error("qr encode failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func (h *Handler) linkStats(w http.ResponseWriter, r *http.Request) {
	link, err := h.service.Stats(r.Context(), r.PathValue("code"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "link not found")
		return
	}
	if err != nil {
		h.logger.Error("stats failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	writeJSON(w, http.StatusOK, h.toResponse(link))
}

func (h *Handler) toResponse(link store.Link) linkResponse {
	expired := link.ExpiresAt != nil && !time.Now().UTC().Before(*link.ExpiresAt)
	return linkResponse{
		Code:      link.Code,
		URL:       link.URL,
		ShortURL:  h.baseURL + "/" + link.Code,
		QRURL:     h.baseURL + "/qr/" + link.Code,
		Clicks:    link.Clicks,
		MaxClicks: link.MaxClicks,
		ExpiresAt: link.ExpiresAt,
		Expired:   expired,
		CreatedAt: link.CreatedAt,
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// writeGone renders a small themed page for expired / exhausted links.
func writeGone(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusGone)
	_, _ = io.WriteString(w, `<!doctype html><html lang="pt-BR"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Link indisponível</title><style>body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#0a0f1e;color:#e8ecf5;font-family:ui-sans-serif,system-ui,sans-serif;text-align:center;padding:24px}.card{max-width:420px}h1{font-size:26px;margin:0 0 10px}p{color:#94a0b8;margin:0;line-height:1.5}a{color:#22d3ee;text-decoration:none}a:hover{text-decoration:underline}</style></head><body><div class="card"><h1>`+message+`</h1><p>Volte para <a href="/">a página inicial</a> para criar um novo link.</p></div></body></html>`)
}

func (h *Handler) clientIP(r *http.Request) string {
	// Only honor forwarded headers when explicitly running behind a trusted
	// reverse proxy; otherwise the header can be spoofed by any client.
	if h.trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			// Leftmost address is the original client.
			if i := strings.IndexByte(xff, ','); i != -1 {
				return strings.TrimSpace(xff[:i])
			}
			return strings.TrimSpace(xff)
		}
		if xri := r.Header.Get("X-Real-IP"); xri != "" {
			return strings.TrimSpace(xri)
		}
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type rateLimiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	entries   map[string]rateEntry
	lastPurge time.Time
}

type rateEntry struct {
	count int
	reset time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		limit:   limit,
		window:  window,
		entries: make(map[string]rateEntry),
	}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	l.purge(now)

	entry, found := l.entries[key]
	if !found || now.After(entry.reset) {
		l.entries[key] = rateEntry{count: 1, reset: now.Add(l.window)}
		return true
	}
	if entry.count >= l.limit {
		return false
	}

	entry.count++
	l.entries[key] = entry
	return true
}

// purge drops expired entries so the map stays bounded instead of growing
// forever as distinct client IPs come and go. Runs at most once per window.
func (l *rateLimiter) purge(now time.Time) {
	if now.Sub(l.lastPurge) < l.window {
		return
	}
	l.lastPurge = now
	for key, entry := range l.entries {
		if now.After(entry.reset) {
			delete(l.entries, key)
		}
	}
}
