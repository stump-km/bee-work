package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ownerStateInput struct {
	OwnerID string `json:"owner_id"`
}

func TestChatStateFeedIsAvailableOnlyToChatGatewayOwner(t *testing.T) {
	var receivedOwner string
	busMCP:=mcp.NewServer(&mcp.Implementation{Name:"state-bus-test",Version:"test"},nil)
	mcp.AddTool(busMCP,&mcp.Tool{Name:"bus_state"},func(ctx context.Context,req *mcp.CallToolRequest,in ownerStateInput)(*mcp.CallToolResult,ChatStateOutput,error){
		receivedOwner=in.OwnerID
		return nil,ChatStateOutput{Tasks:[]Task{{ID:"task-a",Status:"completed"}}},nil
	})
	busHandler:=mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return busMCP},nil)
	busHTTP:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		if r.Header.Get("Authorization")!="Bearer bus-secret"{http.Error(w,"unauthorized",http.StatusUnauthorized);return}
		busHandler.ServeHTTP(w,r)
	}))
	t.Cleanup(busHTTP.Close)
	gate:=&Gate{bus:&Bus{url:busHTTP.URL,tok:"bus-secret"}}

	call:=func(client Client)(*mcp.CallToolResult,error){
		t.Helper()
		handler:=mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return gate.buildServer(client)},nil)
		httpServer:=httptest.NewServer(handler)
		defer httpServer.Close()
		ctx,cancel:=context.WithTimeout(context.Background(),10*time.Second)
		defer cancel()
		mcpClient:=mcp.NewClient(&mcp.Implementation{Name:"chat-state-test",Version:"test"},nil)
		session,err:=mcpClient.Connect(ctx,&mcp.StreamableClientTransport{Endpoint:httpServer.URL},nil)
		if err!=nil{return nil,err}
		defer session.Close()
		return session.CallTool(ctx,&mcp.CallToolParams{Name:"chat_state",Arguments:map[string]any{}})
	}

	chatClient:=Client{Name:"chat-gateway",ClientID:"chat-gateway",OwnerID:"chat-owner",Role:"chat-gateway",AllowedTools:[]string{"chat_state"}}
	result,err:=call(chatClient)
	if err!=nil||result==nil||result.IsError{t.Fatalf("Chat Gateway task feed failed: err=%v result=%#v",err,result)}
	if receivedOwner!="chat-owner"{t.Fatalf("Chat Gateway task feed was not owner-scoped: owner=%q",receivedOwner)}

	ownerClient:=Client{Name:"owner-console",ClientID:"owner-console",OwnerID:"owner-a",Role:"commander",AllowedTools:[]string{"chat_state"}}
	denied,deniedErr:=call(ownerClient)
	if deniedErr==nil&&(denied==nil||!denied.IsError){t.Fatal("ordinary owner client was allowed to call internal chat_state")}
}
