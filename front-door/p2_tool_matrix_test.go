package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestFrontDoorRegistersOnlyAllowlistedTools(t *testing.T) {
	cases := []struct {
		name string
		client Client
		deniedTool string
	}{
		{
			name: "commander",
			client: Client{Name:"commander",Role:"commander",OwnerID:"owner-a",AllowedTools:[]string{"post_task"}},
			deniedTool: "claim_next_task",
		},
		{
			name: "worker",
			client: Client{Name:"researcher",Role:"researcher",AgentID:"worker-a",AllowedTools:[]string{"claim_next_task"}},
			deniedTool: "post_task",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name,func(t *testing.T){
			gate:=&Gate{}
			handler:=mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return gate.buildServer(tc.client)},nil)
			httpServer:=httptest.NewServer(handler)
			t.Cleanup(httpServer.Close)
			client:=mcp.NewClient(&mcp.Implementation{Name:"allowlist-test",Version:"test"},nil)
			session,err:=client.Connect(context.Background(),&mcp.StreamableClientTransport{Endpoint:httpServer.URL},nil)
			if err!=nil { t.Fatalf("connect MCP test session: %v",err) }
			t.Cleanup(func(){_ = session.Close()})
			result,callErr:=session.CallTool(context.Background(),&mcp.CallToolParams{Name:tc.deniedTool,Arguments:map[string]any{}})
			if callErr==nil && (result==nil || !result.IsError) {
				t.Fatalf("tool %q was exposed to %s despite missing allowlist entry",tc.deniedTool,tc.name)
			}
		})
	}
}
