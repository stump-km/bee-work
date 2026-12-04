package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestChatGatewayArtifactReadIsBoundToSession(t *testing.T) {
	var received GetArtifactInput
	busMCP := mcp.NewServer(&mcp.Implementation{Name:"artifact-bus-test",Version:"test"}, nil)
	mcp.AddTool(busMCP, &mcp.Tool{Name:"get_artifact"}, func(ctx context.Context, req *mcp.CallToolRequest, in GetArtifactInput) (*mcp.CallToolResult, GetArtifactOutput, error) {
		received = in
		return nil, GetArtifactOutput{Found:true,ArtifactKey:in.ArtifactKey,Content:"session result"},nil
	})
	busHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return busMCP},nil)
	busHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		if r.Header.Get("Authorization")!="Bearer bus-secret" { http.Error(w,"unauthorized",http.StatusUnauthorized); return }
		busHandler.ServeHTTP(w,r)
	}))
	t.Cleanup(busHTTP.Close)
	gate := &Gate{bus:&Bus{url:busHTTP.URL,tok:"bus-secret"}}

	call := func(client Client, sessionID string) (*mcp.CallToolResult,error) {
		t.Helper()
		handler := mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return gate.buildServer(client)},nil)
		httpServer := httptest.NewServer(handler)
		defer httpServer.Close()
		ctx,cancel := context.WithTimeout(context.Background(),10*time.Second)
		defer cancel()
		mcpClient := mcp.NewClient(&mcp.Implementation{Name:"artifact-scope-test",Version:"test"},nil)
		session,err := mcpClient.Connect(ctx,&mcp.StreamableClientTransport{Endpoint:httpServer.URL},nil)
		if err!=nil { return nil,err }
		defer session.Close()
		return session.CallTool(ctx,&mcp.CallToolParams{Name:"get_artifact",Arguments:map[string]any{"artifact_key":"result-key","session_id":sessionID}})
	}

	chatClient := Client{Name:"chat-gateway",ClientID:"chat-gateway",OwnerID:"chat-owner",Role:"chat-gateway",AllowedTools:[]string{"get_artifact"}}
	result,err := call(chatClient,"browser-session-a")
	if err!=nil || result==nil || result.IsError { t.Fatalf("session-scoped chat artifact read failed: err=%v result=%#v",err,result) }
	if received.OwnerID!="" || received.SessionID!="browser-session-a" {
		t.Fatalf("chat Gateway did not preserve session-only scope: %+v",received)
	}

	missingSession,missingErr := call(chatClient,"")
	if missingErr==nil && (missingSession==nil || !missingSession.IsError) {
		t.Fatal("chat Gateway artifact read without a session was accepted")
	}

	ownerClient := Client{Name:"owner-console",ClientID:"owner-console",OwnerID:"owner-a",Role:"commander",AllowedTools:[]string{"get_artifact"}}
	result,err = call(ownerClient,"attacker-session")
	if err!=nil || result==nil || result.IsError { t.Fatalf("owner artifact read failed: err=%v result=%#v",err,result) }
	if received.OwnerID!="owner-a" || received.SessionID!="" {
		t.Fatalf("ordinary owner request retained caller-controlled session scope: %+v",received)
	}
}
