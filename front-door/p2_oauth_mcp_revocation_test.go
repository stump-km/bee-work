package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOAuthRevocationInvalidatesAuthenticatedFrontDoorMCPSession(t *testing.T) {
	oauthStore, accessToken, _ := newOAuthRevocationTestStore(t)
	registry := &RegistryStore{path: filepath.Join(t.TempDir(), "clients.json")}
	if err := registry.Upsert(Client{
		Name: "registry-owner", ClientID: "oauth-client-1", OwnerID: "oauth-owner",
		Role: "commander", AllowedTools: []string{"post_task"},
	}); err != nil { t.Fatal(err) }

	var received PostTaskInput
	busMCP := mcp.NewServer(&mcp.Implementation{Name:"oauth-bus-test",Version:"test"}, nil)
	mcp.AddTool(busMCP, &mcp.Tool{Name:"post_task"}, func(ctx context.Context, req *mcp.CallToolRequest, in PostTaskInput) (*mcp.CallToolResult, PostTaskOutput, error) {
		received = in
		return nil, PostTaskOutput{ID:"oauth-task",Status:"pending",TargetRole:in.TargetRole}, nil
	})
	busHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return busMCP }, nil)
	busHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bus-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		busHandler.ServeHTTP(w,r)
	}))
	t.Cleanup(busHTTP.Close)

	audit, err := NewAudit(filepath.Join(t.TempDir(),"audit.log"))
	if err != nil { t.Fatal(err) }
	gate := &Gate{bus:&Bus{url:busHTTP.URL,tok:"bus-secret"},registry:registry,audit:audit,oauth:oauthStore}
	if bound, ok := gate.resolveClient(accessToken); !ok || bound.Name != "registry-owner" {
		t.Fatalf("OAuth token did not resolve to expected registry client: %#v ok=%v",bound,ok)
	}
	gateHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		client, ok := clientFromContext(r.Context())
		if !ok { return gate.buildServer(Client{}) }
		return gate.buildServer(client)
	}, nil)
	mux := http.NewServeMux()
	mux.Handle("/mcp",gate.authAudit(gateHandler))
	mux.Handle("/revoke",gate.oauthAudit(gate.handleRevoke))
	gateHTTP := httptest.NewServer(mux)
	t.Cleanup(gateHTTP.Close)

	ctx,cancel := context.WithTimeout(context.Background(),30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name:"oauth-gate-test",Version:"test"},nil)
	session, err := client.Connect(ctx,&mcp.StreamableClientTransport{
		Endpoint:gateHTTP.URL+"/mcp",
		HTTPClient:&http.Client{Transport:authRT{tok:accessToken,base:http.DefaultTransport}},
	},nil)
	if err != nil { t.Fatalf("OAuth token failed to initialize Front Door MCP session: %v",err) }
	t.Cleanup(func(){ _ = session.Close() })

	first, err := session.CallTool(ctx,&mcp.CallToolParams{Name:"post_task",Arguments:map[string]any{
		"title":"OAuth task","target_role":"researcher","payload":"verify OAuth identity forwarding",
	}})
	if err != nil || first.IsError { t.Fatalf("OAuth MCP call failed before revocation: err=%v result=%#v",err,first) }
	if received.OwnerID!="oauth-owner" || received.ClientID!="oauth-client-1" || received.CreatedBy!="registry-owner" {
		t.Fatalf("OAuth identity was not injected from registry: %#v",received)
	}

	form:=url.Values{"client_id":{"oauth-client-1"},"client_secret":{"client-secret"},"token":{accessToken}}
	resp,err:=http.PostForm(gateHTTP.URL+"/revoke",form)
	if err!=nil { t.Fatalf("POST /revoke failed: %v",err) }
	_ = resp.Body.Close()
	if resp.StatusCode!=http.StatusOK { t.Fatalf("revoke status=%d, want 200",resp.StatusCode) }

	second, callErr:=session.CallTool(ctx,&mcp.CallToolParams{Name:"post_task",Arguments:map[string]any{
		"title":"after revoke","target_role":"researcher","payload":"must be rejected",
	}})
	if callErr==nil && (second==nil || !second.IsError) {
		t.Fatal("revoked OAuth token was accepted by an already-open MCP session")
	}
	if _,ok:=gate.resolveClient(accessToken); ok {
		t.Fatal("revoked OAuth access token still resolves through Gate")
	}
}
