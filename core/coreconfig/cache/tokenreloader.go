package cache

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

type tokenDenial struct {
	key   string
	token *string
}

// TokenReloader retries complete token-set acquisition after an expired token
// is observed. Existing credentials remain cached on failure.
type TokenReloader struct {
	cache    *TokenCache
	keys     []string
	interval time.Duration
	refresh  func(context.Context) (map[string]TokenInfo, error)
	report   func(error)
	denied   chan tokenDenial
}

func NewTokenReloader(tokens *TokenCache, keys []string, interval time.Duration, refresh func(context.Context) (map[string]TokenInfo, error), report func(error)) (*TokenReloader, error) {
	if tokens == nil || len(keys) == 0 || interval <= 0 || refresh == nil || report == nil {
		return nil, errors.New("invalid token reloader configuration")
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if key == "" || seen[key] {
			return nil, errors.New("invalid token reloader key")
		}
		seen[key] = true
		info, ok := tokens.GetTokenInfo(key)
		if !ok || info.Token == nil || !info.ExpirationKnown {
			return nil, fmt.Errorf("missing expiration metadata for %s", key)
		}
	}
	return &TokenReloader{
		cache: tokens, keys: append([]string(nil), keys...), interval: interval,
		refresh: refresh, report: report, denied: make(chan tokenDenial, len(keys)),
	}, nil
}

// NotifyResponse should be called with the token actually used in the request.
func (r *TokenReloader) NotifyResponse(key string, token *string, status int, now time.Time) bool {
	if status != http.StatusForbidden {
		return false
	}
	return r.NotifyExpired(key, token, now)
}

// NotifyExpired schedules a refresh when a requested cached token is expired.
func (r *TokenReloader) NotifyExpired(key string, token *string, now time.Time) bool {
	managed := false
	for _, k := range r.keys {
		if k == key {
			managed = true
			break
		}
	}
	info, ok := r.cache.GetTokenInfo(key)
	if !managed || !ok || !tokenExpired(info, token, now) {
		return false
	}
	select {
	case r.denied <- tokenDenial{key: key, token: info.Token}:
	default:
	}
	return true
}

func (r *TokenReloader) expired(key string, token *string, now time.Time) bool {
	info, ok := r.cache.GetTokenInfo(key)
	return ok && tokenExpired(info, token, now)
}

func tokenExpired(info TokenInfo, token *string, now time.Time) bool {
	return token != nil && info.Token != nil && *info.Token == *token && info.ExpirationKnown &&
		!info.ExpiresAt.IsZero() && !now.Before(info.ExpiresAt)
}

// Run exits when ctx is cancelled. Only one Run should be active per reloader.
func (r *TokenReloader) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case denial := <-r.denied:
			if r.expired(denial.key, denial.token, time.Now()) {
				r.retry(ctx, denial)
			}
		}
	}
}

func (r *TokenReloader) retry(ctx context.Context, denial tokenDenial) {
	for r.expired(denial.key, denial.token, time.Now()) {
		if _, err := r.replace(ctx, denial); err == nil {
			return
		} else {
			if ctx.Err() != nil {
				return
			}
			r.report(err)
		}
		timer := time.NewTimer(r.interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return
		case <-timer.C:
		}
	}
}

func (r *TokenReloader) replace(ctx context.Context, denial tokenDenial) (bool, error) {
	replacement, err := r.refresh(ctx)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if len(replacement) != len(r.keys) {
		return false, errors.New("incomplete replacement token set")
	}
	now := time.Now()
	for _, key := range r.keys {
		info, ok := replacement[key]
		if !ok || info.Token == nil || *info.Token == "" || !info.ExpirationKnown ||
			(!info.ExpiresAt.IsZero() && !now.Before(info.ExpiresAt)) {
			return false, fmt.Errorf("invalid replacement token for %s", key)
		}
	}
	return r.cache.replaceExpired(denial.key, denial.token, replacement)
}
