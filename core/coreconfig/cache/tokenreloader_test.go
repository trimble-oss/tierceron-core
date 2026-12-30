package cache

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestTokenReloaderRequiresExpiredForbidden(t *testing.T) {
	tc := NewTokenCacheEmpty()
	old, current, permanent, other := "old", "current", "permanent", "other"
	now := time.Now()
	if err := tc.AddTokens(map[string]TokenInfo{
		"old":       {Token: &old, ExpiresAt: now.Add(-time.Minute), ExpirationKnown: true},
		"current":   {Token: &current, ExpiresAt: now.Add(time.Minute), ExpirationKnown: true},
		"permanent": {Token: &permanent, ExpirationKnown: true},
		"other":     {Token: &other, ExpiresAt: now.Add(-time.Minute), ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	reloader, err := NewTokenReloader(tc, []string{"old", "current", "permanent"}, time.Second, func(context.Context) (map[string]TokenInfo, error) {
		return nil, errors.New("unexpected refresh")
	}, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key    string
		token  *string
		status int
	}{
		{"old", &old, http.StatusUnauthorized},
		{"old", &current, http.StatusForbidden},
		{"current", &current, http.StatusForbidden},
		{"permanent", &permanent, http.StatusForbidden},
		{"other", &other, http.StatusForbidden},
	} {
		if reloader.NotifyResponse(tc.key, tc.token, tc.status, now) {
			t.Fatalf("unexpected notification for %s", tc.key)
		}
	}
	if !reloader.NotifyResponse("old", &old, http.StatusForbidden, now) {
		t.Fatal("expired forbidden response was not reported")
	}
	if reloader.NotifyExpired("current", &current, now) {
		t.Fatal("unexpired requested token triggered refresh")
	}
	if !reloader.NotifyExpired("old", &old, now) {
		t.Fatal("expired requested token did not trigger refresh")
	}
}

func TestTokenReloaderRetriesWithoutReplacingOnFailure(t *testing.T) {
	tc := NewTokenCacheEmpty()
	oldA, oldB, newA, newB := "old-a", "old-b", "new-a", "new-b"
	past, future := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	if err := tc.AddTokens(map[string]TokenInfo{
		"a": {Token: &oldA, ExpiresAt: past, ExpirationKnown: true},
		"b": {Token: &oldB, ExpiresAt: past, ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	failures := make(chan error, 2)
	done := make(chan struct{})
	reloader, err := NewTokenReloader(tc, []string{"a", "b"}, time.Millisecond, func(context.Context) (map[string]TokenInfo, error) {
		switch attempts.Add(1) {
		case 1:
			return nil, errors.New("not rotated")
		case 2:
			return map[string]TokenInfo{"a": {Token: &newA, ExpiresAt: future, ExpirationKnown: true}}, nil
		default:
			close(done)
			return map[string]TokenInfo{
				"a": {Token: &newA, ExpiresAt: future, ExpirationKnown: true},
				"b": {Token: &newB, ExpiresAt: future, ExpirationKnown: true},
			}, nil
		}
	}, func(err error) {
		a, aOK := tc.GetTokenInfo("a")
		b, bOK := tc.GetTokenInfo("b")
		if !aOK || !bOK || a.Token != &oldA || b.Token != &oldB ||
			!a.ExpirationKnown || !b.ExpirationKnown || !a.ExpiresAt.Equal(past) || !b.ExpiresAt.Equal(past) {
			t.Error("failed refresh replaced existing tokens")
		}
		failures <- err
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { defer close(finished); reloader.Run(ctx) }()
	defer func() { cancel(); <-finished }()
	if !reloader.NotifyResponse("a", &oldA, http.StatusForbidden, time.Now()) {
		t.Fatal("expected expired notification")
	}
	for range 2 {
		select {
		case <-failures:
		case <-time.After(time.Second):
			t.Fatal("refresh did not retry")
		}
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("refresh did not complete")
	}
	deadline := time.After(time.Second)
	for tc.GetToken("a") != &newA || tc.GetToken("b") != &newB {
		select {
		case <-deadline:
			t.Fatal("complete replacement was not published")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestTokenReloaderCancellationDoesNotPublish(t *testing.T) {
	tokens := NewTokenCacheEmpty()
	old, replacement := "old", "new"
	if err := tokens.AddTokens(map[string]TokenInfo{
		"token": {Token: &old, ExpiresAt: time.Now().Add(-time.Minute), ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}

	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	reported := make(chan error, 1)
	reloader, err := NewTokenReloader(tokens, []string{"token"}, time.Second, func(context.Context) (map[string]TokenInfo, error) {
		close(started)
		<-release
		return map[string]TokenInfo{
			"token": {Token: &replacement, ExpiresAt: time.Now().Add(time.Hour), ExpirationKnown: true},
		}, nil
	}, func(err error) { reported <- err })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { defer close(finished); reloader.Run(ctx) }()
	if !reloader.NotifyResponse("token", &old, http.StatusForbidden, time.Now()) {
		cancel()
		t.Fatal("expected expired notification")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("refresh did not start")
	}
	cancel()
	close(release)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("reloader did not stop")
	}
	if tokens.GetToken("token") != &old {
		t.Fatal("cancelled refresh replaced the token")
	}
	select {
	case err := <-reported:
		t.Fatalf("cancellation was reported as refresh failure: %v", err)
	default:
	}
}
