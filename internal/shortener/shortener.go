package shortener

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"

	"github.com/Fonsecax/URL-Shortener/internal/store"
)

const (
	alphabet    = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	codeLength  = 7
	maxAttempts = 5
)

var ErrInvalidURL = errors.New("invalid URL: only http and https URLs with a host are allowed")

type Service struct {
	store *store.Store
}

func New(s *store.Store) *Service {
	return &Service{store: s}
}

func (s *Service) Shorten(ctx context.Context, rawURL string) (store.Link, error) {
	targetURL, err := NormalizeURL(rawURL)
	if err != nil {
		return store.Link{}, err
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		code, err := newCode()
		if err != nil {
			return store.Link{}, err
		}

		err = s.store.Create(ctx, code, targetURL)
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

func (s *Service) Resolve(ctx context.Context, code string) (store.Link, error) {
	link, err := s.store.Get(ctx, code)
	if err != nil {
		return store.Link{}, err
	}

	if err := s.store.IncrementClicks(ctx, code); err != nil {
		return store.Link{}, err
	}
	link.Clicks++

	return link, nil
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
