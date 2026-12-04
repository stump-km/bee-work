package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func forceOAuthSaveFailure(t *testing.T, store *OAuthStore) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state-target")
	if err := os.Mkdir(path, 0o700); err != nil { t.Fatal(err) }
	store.path = path // rename(file, existing directory) must fail
}

func TestOAuthRegisterAndRequestPersistenceFailuresRollBack(t *testing.T) {
	store, err := NewOAuthStore(filepath.Join(t.TempDir(), "oauth.json"))
	if err != nil { t.Fatal(err) }
	forceOAuthSaveFailure(t, store)

	if _, _, err := store.Register(registerRequest{
		ClientName: "test-app", RedirectURIs: []string{"https://example.test/callback"},
		GrantTypes: []string{"authorization_code"}, ResponseTypes: []string{"code"},
		TokenEndpointAuthMethod: "none",
	}); err == nil { t.Fatal("Register unexpectedly persisted to an invalid path") }
	if len(store.data.Clients) != 0 { t.Fatalf("failed Register left %d in-memory clients", len(store.data.Clients)) }

	if _, err := store.CreateRequest("client", "https://example.test/callback", "state", "challenge", "bus", "resource"); err == nil {
		t.Fatal("CreateRequest unexpectedly persisted to an invalid path")
	}
	if len(store.data.Requests) != 0 { t.Fatalf("failed CreateRequest left %d in-memory requests", len(store.data.Requests)) }
}

func TestOAuthConsumeAndBindPersistenceFailuresRollBack(t *testing.T) {
	store, err := NewOAuthStore(filepath.Join(t.TempDir(), "oauth.json"))
	if err != nil { t.Fatal(err) }
	store.data.Clients = []OAuthClient{{ID:"client-1",Status:"pending"}}
	store.data.Requests = []AuthRequest{{IDHash:hashToken("tx-1"),OAuthClientID:"client-1",ExpiresAt:time.Now().Add(time.Hour)}}
	forceOAuthSaveFailure(t, store)

	if _, ok := store.ConsumeRequest("tx-1"); ok { t.Fatal("ConsumeRequest succeeded despite persistence failure") }
	if len(store.data.Requests) != 1 || store.data.Requests[0].Used { t.Fatalf("failed ConsumeRequest mutated request state: %#v",store.data.Requests) }

	if _, _, err := store.BindAndCode("tx-1","registry-owner"); err == nil { t.Fatal("BindAndCode unexpectedly persisted to an invalid path") }
	if store.data.Clients[0].Status != "pending" || store.data.Clients[0].BoundClient != "" {
		t.Fatalf("failed BindAndCode left client bound: %#v",store.data.Clients[0])
	}
	if store.data.Requests[0].Used || len(store.data.Codes) != 0 {
		t.Fatalf("failed BindAndCode consumed request or issued code: request=%#v codes=%d",store.data.Requests[0],len(store.data.Codes))
	}
}

func TestOAuthCodeExchangePersistenceFailureRollsBack(t *testing.T) {
	store, err := NewOAuthStore(filepath.Join(t.TempDir(), "oauth.json"))
	if err != nil { t.Fatal(err) }
	store.data.Clients = []OAuthClient{{ID:"client-1",Status:"bound",BoundClient:"registry-owner"}}
	store.data.Codes = []AuthCode{{Hash:hashToken("code-1"),OAuthClientID:"client-1",BoundClient:"registry-owner",RedirectURI:"https://example.test/callback",CodeChallenge:pkceChallenge("verifier"),ExpiresAt:time.Now().Add(time.Hour)}}
	forceOAuthSaveFailure(t, store)

	if _, _, _, err := store.ExchangeCode("client-1","","code-1","https://example.test/callback","verifier",""); err == nil {
		t.Fatal("ExchangeCode unexpectedly persisted to an invalid path")
	}
	if len(store.data.Codes) != 1 || store.data.Codes[0].Used || len(store.data.Tokens) != 0 {
		t.Fatalf("failed ExchangeCode left partial state: codes=%#v tokens=%d",store.data.Codes,len(store.data.Tokens))
	}
}

func TestOAuthRefreshAndRevocationPersistenceFailuresRollBack(t *testing.T) {
	store, access, refresh := newOAuthRevocationTestStore(t)
	forceOAuthSaveFailure(t, store)

	if _, _, _, err := store.Refresh("oauth-client-1","client-secret",refresh); err == nil {
		t.Fatal("Refresh unexpectedly persisted to an invalid path")
	}
	if len(store.data.Tokens) != 1 || store.data.Tokens[0].Revoked {
		t.Fatalf("failed Refresh revoked or appended token state: %#v",store.data.Tokens)
	}
	if _, ok := store.ResolveAccess(access); !ok { t.Fatal("failed Refresh invalidated the previous access token") }

	if err := store.RevokeToken("oauth-client-1","client-secret","access-secret"); err == nil {
		t.Fatal("RevokeToken unexpectedly persisted to an invalid path")
	}
	if len(store.data.Tokens) != 1 || store.data.Tokens[0].Revoked {
		t.Fatalf("failed RevokeToken left token revoked: %#v",store.data.Tokens)
	}
	if _, ok := store.ResolveAccess(access); !ok { t.Fatal("failed RevokeToken invalidated the previous access token") }
}
