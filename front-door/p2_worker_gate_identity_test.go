package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestWorkerGateBindsClaimIdentityFromRegistry(t *testing.T) {
	var received ClaimTaskInput
	busMCP := mcp.NewServer(&mcp.Implementation{Name:"worker-bus-test",Version:"test"},nil)
	mcp.AddTool(busMCP,&mcp.Tool{Name:"claim_next_task"},func(ctx context.Context,req *mcp.CallToolRequest,in ClaimTaskInput)(*mcp.CallToolResult,ClaimTaskOutput,error){
		received=in
		return nil,ClaimTaskOutput{Found:false},nil
	})
	busHandler:=mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return busMCP},nil)
	busHTTP:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		if r.Header.Get("Authorization")!="Bearer bus-secret" { http.Error(w,"unauthorized",http.StatusUnauthorized); return }
		busHandler.ServeHTTP(w,r)
	}))
	t.Cleanup(busHTTP.Close)

	registry:=&RegistryStore{path:filepath.Join(t.TempDir(),"clients.json")}
	if err:=registry.Upsert(Client{
		Name:"worker-alpha",ClientID:"client-alpha",AgentID:"agent-alpha",
		TokenHash:hashToken("worker-token"),Role:"deepseek",
		AllowedTools:[]string{"claim_next_task"},
	});err!=nil{t.Fatal(err)}
	audit,err:=NewAudit(filepath.Join(t.TempDir(),"audit.log"))
	if err!=nil{t.Fatal(err)}
	gate:=&Gate{bus:&Bus{url:busHTTP.URL,tok:"bus-secret"},registry:registry,audit:audit}
	gateHandler:=mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{
		client,ok:=clientFromContext(r.Context())
		if !ok{return gate.buildServer(Client{})}
		return gate.buildServer(client)
	},nil)
	gateHTTP:=httptest.NewServer(gate.authAudit(gateHandler))
	t.Cleanup(gateHTTP.Close)

	ctx,cancel:=context.WithTimeout(context.Background(),10*time.Second)
	defer cancel()
	client:=mcp.NewClient(&mcp.Implementation{Name:"worker-gate-test",Version:"test"},nil)
	session,err:=client.Connect(ctx,&mcp.StreamableClientTransport{
		Endpoint:gateHTTP.URL,
		HTTPClient:&http.Client{Transport:authRT{tok:"worker-token",base:http.DefaultTransport}},
	},nil)
	if err!=nil{t.Fatalf("worker could not connect through Gate: %v",err)}
	defer session.Close()
	result,err:=session.CallTool(ctx,&mcp.CallToolParams{Name:"claim_next_task",Arguments:map[string]any{
		"role":"admin","agent_id":"victim-agent",
	}})
	if err!=nil||result==nil||result.IsError{t.Fatalf("worker claim request failed: err=%v result=%#v",err,result)}
	if received.Role!="deepseek"||received.AgentID!="agent-alpha"{
		t.Fatalf("Bus received caller-controlled worker identity: role=%q agent=%q",received.Role,received.AgentID)
	}
}
