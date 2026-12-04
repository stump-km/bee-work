package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newOAuthRevocationTestStore(t *testing.T) (*OAuthStore, string, string) {
	t.Helper()
	store, err := NewOAuthStore(filepath.Join(t.TempDir(), "oauth.json"))
	if err != nil {
		t.Fatal(err)
	}
	client := OAuthClient{
		ID: "oauth-client-1", SecretHash: hashToken("client-secret"),
		Status: "bound", BoundClient: "registry-owner",
	}
	record := TokenRecord{
		Family: "family-1", OAuthClientID: client.ID, BoundClient: client.BoundClient,
		AccessHash: hashToken("access-secret"), RefreshHash: hashToken("refresh-secret"),
		AccessExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(24 * time.Hour),
	}
	store.data.Clients = []OAuthClient{client}
	store.data.Tokens = []TokenRecord{record}
	if err := store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	return store, "access-secret", "refresh-secret"
}

func TestOAuthRevokeInvalidatesAccessAndRefreshPair(t *testing.T) {
	store, access, refresh := newOAuthRevocationTestStore(t)
	if bound, ok := store.ResolveAccess(access); !ok || bound != "registry-owner" {
		t.Fatalf("access token should resolve before revocation: bound=%q ok=%v", bound, ok)
	}
	if err := store.RevokeToken("oauth-client-1", "client-secret", access); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.ResolveAccess(access); ok {
		t.Fatal("access token still resolves after revocation")
	}
	if _, _, _, err := store.Refresh("oauth-client-1", "client-secret", refresh); err == nil || err.Error() != "invalid_grant" {
		t.Fatalf("refresh token should be revoked with its pair, got err=%v", err)
	}
}

func TestOAuthRevokeRequiresOwningClientAuthentication(t *testing.T) {
	store, access, _ := newOAuthRevocationTestStore(t)
	if err := store.RevokeToken("oauth-client-1", "wrong-secret", access); err == nil || err.Error() != "invalid_client" {
		t.Fatalf("wrong client secret error = %v, want invalid_client", err)
	}
	if _, ok := store.ResolveAccess(access); !ok {
		t.Fatal("failed revocation attempt invalidated the token")
	}
	if err := store.RevokeToken("another-client", "client-secret", access); err == nil || err.Error() != "invalid_client" {
		t.Fatalf("unknown client error = %v, want invalid_client", err)
	}
	if err := store.RevokeToken("oauth-client-1", "wrong-secret", ""); err == nil || err.Error() != "invalid_client" {
		t.Fatalf("empty token must still require valid client credentials, got %v", err)
	}
	if err := store.RevokeToken("oauth-client-1", "client-secret", ""); err != nil {
		t.Fatalf("authenticated empty-token no-op should succeed, got %v", err)
	}
	if err := store.RevokeToken("oauth-client-1", "client-secret", "unknown-token"); err != nil {
		t.Fatalf("unknown token should be an idempotent no-op, got %v", err)
	}
}

func TestOAuthRevocationHTTPHandler(t *testing.T) {
	store, access, _ := newOAuthRevocationTestStore(t)
	gate := &Gate{oauth: store}

	form := url.Values{"client_id": {"oauth-client-1"}, "client_secret": {"client-secret"}, "token": {access}}
	req := httptest.NewRequest(http.MethodPost, "/revoke", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	gate.handleRevoke(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := store.ResolveAccess(access); ok {
		t.Fatal("HTTP revocation handler did not revoke access token")
	}

	getReq := httptest.NewRequest(http.MethodGet, "/revoke", nil)
	getRec := httptest.NewRecorder()
	gate.handleRevoke(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET revoke status = %d, want 405", getRec.Code)
	}

	missingToken := url.Values{"client_id": {"oauth-client-1"}, "client_secret": {"client-secret"}}
	missingReq := httptest.NewRequest(http.MethodPost, "/revoke", strings.NewReader(missingToken.Encode()))
	missingReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	missingRec := httptest.NewRecorder()
	gate.handleRevoke(missingRec, missingReq)
	if missingRec.Code != http.StatusBadRequest {
		t.Fatalf("missing token status = %d, want 400", missingRec.Code)
	}

	basicForm := url.Values{"token": {"access-secret"}}
	basicReq := httptest.NewRequest(http.MethodPost, "/revoke", strings.NewReader(basicForm.Encode()))
	basicReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	basicReq.SetBasicAuth("oauth-client-1", "client-secret")
	basicRec := httptest.NewRecorder()
	gate.handleRevoke(basicRec, basicReq)
	if basicRec.Code != http.StatusOK {
		t.Fatalf("Basic-auth revoke status = %d, want 200; body=%s", basicRec.Code, basicRec.Body.String())
	}
}
