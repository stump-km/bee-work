package main

import "testing"

func TestOAuthRefreshTokenReuseRevokesEntireFamily(t *testing.T) {
	store, oldAccess, oldRefresh := newOAuthRevocationTestStore(t)
	newAccess, _, _, err := store.Refresh("oauth-client-1", "client-secret", oldRefresh)
	if err != nil { t.Fatalf("initial refresh failed: %v", err) }
	if _, ok := store.ResolveAccess(newAccess); !ok { t.Fatal("new access token did not resolve after rotation") }

	if _, _, _, err := store.Refresh("oauth-client-1", "client-secret", oldRefresh); err == nil || err.Error() != "invalid_grant" {
		t.Fatalf("reused refresh token error = %v, want invalid_grant", err)
	}
	if _, ok := store.ResolveAccess(oldAccess); ok {
		t.Fatal("old access token remained active after refresh-token reuse detection")
	}
	if _, ok := store.ResolveAccess(newAccess); ok {
		t.Fatal("successor access token remained active after refresh-token reuse detection")
	}
	if len(store.data.Tokens) != 2 {
		t.Fatalf("token family record count = %d, want 2", len(store.data.Tokens))
	}
	for _, token := range store.data.Tokens {
		if !token.Revoked { t.Fatalf("token family member was not revoked: %#v", token) }
	}
}
