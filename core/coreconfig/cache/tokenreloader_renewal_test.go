package cache

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestTokenReloaderStopsRetryWhenTokenIsValid(t *testing.T) {
	for _, renew := range []bool{false, true} {
		name := "replaced"
		if renew {
			name = "renewed"
		}
		t.Run(name, func(t *testing.T) {
			tokens := NewTokenCacheEmpty()
			old, replacement := "old", "new"
			current := &replacement
			if renew {
				current = &old
			}
			if err := tokens.AddTokens(map[string]TokenInfo{
				"token": {Token: &old, ExpiresAt: time.Now().Add(-time.Minute), ExpirationKnown: true},
			}); err != nil {
				t.Fatal(err)
			}
			calls := make(chan struct{}, 2)
			replaced := make(chan error, 1)
			reloader, err := NewTokenReloader(tokens, []string{"token"}, 10*time.Millisecond, func(context.Context) (map[string]TokenInfo, error) {
				select {
				case calls <- struct{}{}:
				default:
				}
				return nil, errors.New("replacement not yet available")
			}, func(error) {
				err := tokens.AddTokens(map[string]TokenInfo{
					"token": {Token: current, ExpiresAt: time.Now().Add(time.Hour), ExpirationKnown: true},
				})
				select {
				case replaced <- err:
				default:
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			finished := make(chan struct{})
			go func() { defer close(finished); reloader.Run(ctx) }()
			defer func() { cancel(); <-finished }()
			if !reloader.NotifyResponse("token", &old, http.StatusForbidden, time.Now()) {
				t.Fatal("expected expired notification")
			}
			select {
			case err := <-replaced:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("refresh did not start")
			}
			<-calls
			select {
			case <-calls:
				t.Fatal("reloader retried when the token was no longer expired")
			case <-time.After(100 * time.Millisecond):
			}
			if tokens.GetToken("token") != current {
				t.Fatal("valid token was not retained")
			}
		})
	}
}

func TestTokenReloaderDoesNotOverwriteConcurrentRenewal(t *testing.T) {
	tokens := NewTokenCacheEmpty()
	old, replacement := "old", "new"
	if err := tokens.AddTokens(map[string]TokenInfo{
		"token": {Token: &old, ExpiresAt: time.Now().Add(-time.Minute), ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	reloader, err := NewTokenReloader(tokens, []string{"token"}, time.Second, func(context.Context) (map[string]TokenInfo, error) {
		close(started)
		<-release
		return map[string]TokenInfo{
			"token": {Token: &replacement, ExpiresAt: time.Now().Add(time.Hour), ExpirationKnown: true},
		}, nil
	}, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		replaced bool
		err      error
	}
	done := make(chan result, 1)
	go func() {
		replaced, err := reloader.replace(context.Background(), tokenDenial{key: "token", token: &old})
		done <- result{replaced, err}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("refresh did not start")
	}
	renewedUntil := time.Now().Add(2 * time.Hour)
	if err := tokens.AddTokens(map[string]TokenInfo{
		"token": {Token: &old, ExpiresAt: renewedUntil, ExpirationKnown: true},
	}); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	select {
	case result := <-done:
		if result.err != nil || result.replaced {
			t.Fatalf("concurrent renewal was replaced: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("refresh did not finish")
	}
	info, ok := tokens.GetTokenInfo("token")
	if !ok || info.Token != &old || !info.ExpiresAt.Equal(renewedUntil) {
		t.Fatal("concurrently renewed token was changed")
	}
}
