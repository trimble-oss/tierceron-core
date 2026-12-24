package cache

import (
	"errors"
	"strings"
	"sync"
	"time"

	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memonly"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
)

type TokenCache struct {
	VaultAddressPtr *string                                // Vault address
	rcache          *cmap.ConcurrentMap[string, *[]string] // role name, role/secret
	mu              sync.RWMutex
	cache           map[string]TokenInfo
}

// TokenInfo couples a token with its lookup-self expiration. A known zero
// expiration denotes a non-expiring token.
type TokenInfo struct {
	Token           *string
	ExpiresAt       time.Time
	ExpirationKnown bool
}

var protectMemory = memprotectopts.MemProtect

// NewTokenCacheEmpty creates an empty cache without attempting memory protection.
func NewTokenCacheEmpty() *TokenCache {
	rmap := cmap.New[*[]string]()
	tc := &TokenCache{rcache: &rmap, cache: make(map[string]TokenInfo)}
	return tc
}

// NewTokenCache protects supplied nonempty values in memonly builds before publishing them.
// To create an address-only cache, pass an empty token key and a nil token.
func NewTokenCache(tokenKey string, token *string, vaptr *string) (*TokenCache, error) {
	tc := NewTokenCacheEmpty()
	if vaptr != nil && len(*vaptr) > 0 {
		if err := tc.SetVaultAddress(vaptr); err != nil {
			return nil, err
		}
	}
	if token != nil && len(*token) > 0 {
		if err := tc.AddToken(tokenKey, token); err != nil {
			return nil, err
		}
	}
	return tc, nil
}

func (tc *TokenCache) IsEmpty() bool {
	tc.mu.RLock()
	defer tc.mu.RUnlock()
	return len(tc.cache) == 0 && tc.rcache.IsEmpty()
}

func (tc *TokenCache) SetVaultAddress(vaptr *string) error {
	if vaptr == nil || len(*vaptr) == 0 {
		return errors.New("Vault address nil or empty")
	}
	if memonly.IsMemonly() {
		if err := protectMemory(nil, vaptr); err != nil {
			return err
		}
	}
	tc.VaultAddressPtr = vaptr
	return nil
}

func (tc *TokenCache) AddRoleStr(roleKey string, role *string) error {
	if len(roleKey) == 0 {
		return errors.New("key cannot be empty")
	}
	if role == nil || len(*role) == 0 {
		return errors.New("role nil or empty")
	}
	if memonly.IsMemonly() {
		if err := protectMemory(nil, role); err != nil {
			return err
		}
	}

	roleSlice := strings.Split(*role, ":")
	return tc.AddRole(roleKey, &roleSlice)
}

func (tc *TokenCache) AddRole(roleKey string, roleSlice *[]string) error {
	if len(roleKey) == 0 {
		return errors.New("key cannot be empty")
	}
	if roleSlice == nil || len(*roleSlice) == 0 {
		return errors.New("role nil or empty")
	}
	if memonly.IsMemonly() {
		for i := range len(*roleSlice) {
			if err := protectMemory(nil, &(*roleSlice)[i]); err != nil {
				return err
			}
		}
	}
	tc.rcache.Set(roleKey, roleSlice)
	return nil
}

func (tc *TokenCache) GetRole(roleKey string) *[]string {
	return tc.GetRoleStr(&roleKey)
}

func (tc *TokenCache) GetRoleWithDefault(roleKey string, defaultRole string) *[]string {
	return tc.GetRoleStr(&roleKey)
}

func (tc *TokenCache) GetRoleStr(roleKey *string) *[]string {
	if roleKey == nil {
		return nil
	}
	if tc.rcache == nil {
		return nil
	}
	if role, ok := tc.rcache.Get(*roleKey); ok {
		return role
	} else {
		return nil
	}
}

func (tc *TokenCache) AddToken(tokenKey string, token *string) error {
	return tc.AddTokens(map[string]TokenInfo{tokenKey: {Token: token}})
}

// AddTokens validates and publishes a complete token set atomically.
func (tc *TokenCache) AddTokens(tokens map[string]TokenInfo) error {
	if err := prepareTokens(tokens); err != nil {
		return err
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.cache == nil {
		tc.cache = make(map[string]TokenInfo)
	}
	for tokenKey, info := range tokens {
		tc.cache[tokenKey] = info
	}
	return nil
}

func prepareTokens(tokens map[string]TokenInfo) error {
	if len(tokens) == 0 {
		return errors.New("no tokens provided")
	}
	for tokenKey, info := range tokens {
		if len(tokenKey) == 0 {
			return errors.New("key cannot be empty")
		}
		if info.Token == nil || len(*info.Token) == 0 {
			return errors.New("token nil or empty")
		}
	}
	for _, info := range tokens {
		if memonly.IsMemonly() {
			if err := protectMemory(nil, info.Token); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tc *TokenCache) replaceExpired(tokenKey string, token *string, tokens map[string]TokenInfo) (bool, error) {
	if err := prepareTokens(tokens); err != nil {
		return false, err
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	info, ok := tc.cache[tokenKey]
	if !ok || !tokenExpired(info, token, time.Now()) {
		return false, nil
	}
	for key, replacement := range tokens {
		tc.cache[key] = replacement
	}
	return true, nil
}

func (tc *TokenCache) GetToken(tokenKey string) *string {
	info, _ := tc.GetTokenInfo(tokenKey)
	return info.Token
}

func (tc *TokenCache) GetTokenInfo(tokenKey string) (TokenInfo, bool) {
	tc.mu.RLock()
	defer tc.mu.RUnlock()
	info, ok := tc.cache[tokenKey]
	return info, ok
}

// GetTokens returns a consistent snapshot of the requested token entries.
func (tc *TokenCache) GetTokens(keys ...string) map[string]TokenInfo {
	tc.mu.RLock()
	defer tc.mu.RUnlock()
	tokens := make(map[string]TokenInfo, len(keys))
	for _, key := range keys {
		if info, ok := tc.cache[key]; ok {
			tokens[key] = info
		}
	}
	return tokens
}

func (tc *TokenCache) GetTokenStr(tokenKeyPtr *string) *string {
	return tc.GetToken(*tokenKeyPtr)
}

func (tc *TokenCache) Clear() {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	clear(tc.cache)
}

// ClearIfUntracked preserves the entire cache if any token has tracked expiry.
func (tc *TokenCache) ClearIfUntracked() bool {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	for _, info := range tc.cache {
		if info.ExpirationKnown {
			return false
		}
	}
	clear(tc.cache)
	return true
}

func (tc *TokenCache) RemoveToken(tokenKey string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	delete(tc.cache, tokenKey)
}
