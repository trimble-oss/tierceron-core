package cache

import (
	"testing"
	"time"
)

func TestTokenExpirationAndAtomicReplacement(t *testing.T) {
	tc := NewTokenCacheEmpty()
	oldToken, oldCert := "old-token", "old-cert"
	expiry := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := tc.AddTokens(map[string]TokenInfo{
		"token":  {Token: &oldToken, ExpiresAt: expiry, ExpirationKnown: true},
		"ctoken": {Token: &oldCert, ExpiresAt: expiry, ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	info, ok := tc.GetTokenInfo("token")
	if !ok || info.Token != &oldToken || !info.ExpirationKnown || !info.ExpiresAt.Equal(expiry) {
		t.Fatalf("unexpected token metadata: %+v", info)
	}

	newToken := "new-token"
	if err := tc.AddTokens(map[string]TokenInfo{
		"token":  {Token: &newToken},
		"ctoken": {},
	}); err == nil {
		t.Fatal("invalid replacement accepted")
	}
	if tc.GetToken("token") != &oldToken || tc.GetToken("ctoken") != &oldCert {
		t.Fatal("failed replacement changed existing tokens")
	}
}

func TestTokenExpiryIsClearedWhenTokenChanges(t *testing.T) {
	tc := NewTokenCacheEmpty()
	oldToken, newToken := "old", "new"
	if err := tc.AddTokens(map[string]TokenInfo{
		"token": {Token: &oldToken, ExpiresAt: time.Now(), ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tc.AddToken("token", &newToken); err != nil {
		t.Fatal(err)
	}
	info, ok := tc.GetTokenInfo("token")
	if !ok || info.Token != &newToken || info.ExpirationKnown || !info.ExpiresAt.IsZero() {
		t.Fatalf("unexpected replacement metadata: %+v", info)
	}
}

func TestClearIfUntrackedPreservesManagedCredentials(t *testing.T) {
	tc := NewTokenCacheEmpty()
	legacy, managed := "legacy", "managed"
	if err := tc.AddToken("legacy", &legacy); err != nil {
		t.Fatal(err)
	}
	if !tc.ClearIfUntracked() || tc.GetToken("legacy") != nil {
		t.Fatal("untracked cache was not cleared")
	}
	if err := tc.AddTokens(map[string]TokenInfo{
		"legacy":  {Token: &legacy},
		"managed": {Token: &managed, ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	if tc.ClearIfUntracked() || tc.GetToken("legacy") != &legacy || tc.GetToken("managed") != &managed {
		t.Fatal("tracked cache was cleared")
	}
}

func TestGetTokensReturnsConsistentPairsDuringReplacement(t *testing.T) {
	tc := NewTokenCacheEmpty()
	oldToken, oldCert := "old-token", "old-cert"
	newToken, newCert := "new-token", "new-cert"
	old := map[string]TokenInfo{"token": {Token: &oldToken}, "ctoken": {Token: &oldCert}}
	replacement := map[string]TokenInfo{"token": {Token: &newToken}, "ctoken": {Token: &newCert}}
	if err := tc.AddTokens(old); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 1000; i++ {
			if err := tc.AddTokens(replacement); err != nil {
				done <- err
				return
			}
			if err := tc.AddTokens(old); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 1000; i++ {
		snapshot := tc.GetTokens("token", "ctoken", "missing")
		token, cert := snapshot["token"].Token, snapshot["ctoken"].Token
		if !((token == &oldToken && cert == &oldCert) || (token == &newToken && cert == &newCert)) || len(snapshot) != 2 {
			<-done
			t.Fatal("snapshot contained a mixed or unexpected token pair")
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
