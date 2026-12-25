package shortener

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Fonsecax/URL-Shortener/internal/store"
)

const (
	alphabet    = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	codeLength  = 7
	maxAttempts = 5
)

var (
	ErrInvalidURL        = errors.New("invalid URL: only http and https URLs with a host are allowed")
	ErrInvalidAlias      = errors.New("alias inválido: use 3 a 32 caracteres entre letras, números, hífen ou underscore")
	ErrAliasTaken        = errors.New("alias já está em uso")
	ErrInvalidExpiration = errors.New("a expiração deve estar no futuro")
	ErrInvalidMaxClicks  = errors.New("max_clicks deve ser pelo menos 1")
)

var aliasPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{3,32}$`)

// Words that cannot be used as aliases because they collide with app routes.
var reservedAliases = map[string]bool{
	"admin":       true,
	"api":         true,
	"favicon.ico": true,
	"healthz":     true,
	"login":       true,
	"qr":          true,
	"robots.txt":  true,
	"stats":       true,
}

// CreateOptions carries the optional settings when creating a short link.
type CreateOptions struct {
	Alias     string
	ExpiresAt *time.Time
	MaxClicks *int64
}

type Service struct {
	store *store.Store
}

func New(s *store.Store) *Service {
	return &Service{store: s}
}

func (s *Service) Shorten(ctx context.Context, rawURL string, opts CreateOptions) (store.Link, error) {
	targetURL, err := NormalizeURL(rawURL)
	if err != nil {
		return store.Link{}, err
	}

	if opts.ExpiresAt != nil && !opts.ExpiresAt.After(time.Now().UTC()) {
		return store.Link{}, ErrInvalidExpiration
	}
	if opts.MaxClicks != nil && *opts.MaxClicks < 1 {
		return store.Link{}, ErrInvalidMaxClicks
	}

	if opts.Alias != "" {
		if err := ValidateAlias(opts.Alias); err != nil {
			return store.Link{}, err
		}
		params := store.CreateParams{
			Code:      opts.Alias,
			URL:       targetURL,
			ExpiresAt: opts.ExpiresAt,
			MaxClicks: opts.MaxClicks,
		}
		if err := s.store.Create(ctx, params); err != nil {
			if errors.Is(err, store.ErrDuplicate) {
				return store.Link{}, ErrAliasTaken
			}
			return store.Link{}, err
		}
		return s.store.Get(ctx, opts.Alias)
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		code, err := newCode()
		if err != nil {
			return store.Link{}, err
		}

		err = s.store.Create(ctx, store.CreateParams{
			Code:      code,
			URL:       targetURL,
			ExpiresAt: opts.ExpiresAt,
			MaxClicks: opts.MaxClicks,
		})
		if errors.Is(err, store.ErrDuplicate) {
			continue
		}
		if err != nil {
			return store.Link{}, err
		}

		return s.store.Get(ctx, code)
	}

	return store.Link{}, errors.New("could not generate a unique code")
}

// ValidateAlias checks the format and reserved words for a custom alias.
func ValidateAlias(alias string) error {
	if !aliasPattern.MatchString(alias) {
		return ErrInvalidAlias
	}
	if reservedAliases[strings.ToLower(alias)] {
		return ErrInvalidAlias
	}
	return nil
}

func (s *Service) Resolve(ctx context.Context, code string) (store.Link, error) {
	return s.store.Consume(ctx, code)
}

func (s *Service) Stats(ctx context.Context, code string) (store.Link, error) {
	return s.store.Get(ctx, code)
}

func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrInvalidURL
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return "", ErrInvalidURL
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", ErrInvalidURL
	}
	if parsed.Host == "" {
		return "", ErrInvalidURL
	}
	// Reject embedded userinfo (e.g. http://user:pass@host) so credentials are
	// never stored or forwarded on redirect.
	if parsed.User != nil {
		return "", ErrInvalidURL
	}

	return parsed.String(), nil
}

func newCode() (string, error) {
	buf := make([]byte, codeLength)
	for i := range buf {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", fmt.Errorf("generate code: %w", err)
		}
		buf[i] = alphabet[n.Int64()]
	}
	return string(buf), nil
}
