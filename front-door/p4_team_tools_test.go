package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestFrontDoorTeamToolsBindOwnerClientAndSession(t *testing.T) {
	var receivedCommand TeamCommandInput
	var receivedStatus TeamStatusInput
	busMCP := mcp.NewServer(&mcp.Implementation{Name:"team-bus-test",Version:"test"},nil)
	mcp.AddTool(busMCP,&mcp.Tool{Name:"team_command"},func(ctx context.Context, req *mcp.CallToolRequest, in TeamCommandInput)(*mcp.CallToolResult,TeamCommandOutput,error){
		receivedCommand=in
		return nil,TeamCommandOutput{Request:TeamRequestRecord{ID:"team-test",OwnerID:in.OwnerID,ClientID:in.ClientID,SessionID:in.SessionID,Status:"running",AudienceSnapshot:[]TeamParticipant{}},Deliveries:[]TeamDeliveryRecord{}},nil
	})
	mcp.AddTool(busMCP,&mcp.Tool{Name:"team_status"},func(ctx context.Context, req *mcp.CallToolRequest, in TeamStatusInput)(*mcp.CallToolResult,TeamStatusOutput,error){
		receivedStatus=in
		return nil,TeamStatusOutput{Roster:[]AgentPresence{},Deliveries:[]TeamDeliveryStatus{}},nil
	})
	busHandler:=mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return busMCP},nil)
	busHTTP:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		if r.Header.Get("Authorization")!="Bearer bus-secret" { http.Error(w,"unauthorized",http.StatusUnauthorized);return }
		if r.Header.Get("X-Bee-Actor-Owner-ID")!="owner-a" || r.Header.Get("X-Bee-Actor-Client-ID")!="owner-client" || r.Header.Get("X-Bee-Actor-Role")!="commander" {
			http.Error(w,"missing signed owner actor",http.StatusUnauthorized);return
		}
		busHandler.ServeHTTP(w,r)
	}))
	t.Cleanup(busHTTP.Close)

	audit,err:=NewAudit(filepath.Join(t.TempDir(),"audit.log"))
	if err!=nil { t.Fatal(err) }
	gate:=&Gate{bus:&Bus{url:busHTTP.URL,tok:"bus-secret"},audit:audit}
	owner:=Client{Name:"owner-console",ClientID:"owner-client",OwnerID:"owner-a",Role:"commander",AllowedTools:[]string{"team_command","team_status"}}
	ownerHTTP:=httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return gate.buildServer(owner)},nil))
	t.Cleanup(ownerHTTP.Close)
	client:=mcp.NewClient(&mcp.Implementation{Name:"team-owner-test",Version:"test"},nil)
	session,err:=client.Connect(context.Background(),&mcp.StreamableClientTransport{Endpoint:ownerHTTP.URL},nil)
	if err!=nil { t.Fatal(err) }
	t.Cleanup(func(){_ = session.Close()})

	command,err:=session.CallTool(context.Background(),&mcp.CallToolParams{Name:"team_command",Arguments:map[string]any{
		"owner_id":"spoof-owner","client_id":"spoof-client","session_id":"spoof-session",
		"instruction":"broadcast independently","dispatch_mode":"broadcast",
	}})
	if err!=nil || command.IsError { t.Fatalf("owner team_command failed: err=%v content=%#v result=%#v",err,resultText(command),command) }
	if receivedCommand.OwnerID!="owner-a" || receivedCommand.ClientID!="owner-client" || receivedCommand.SessionID!="mcp-client:owner-client" {
		t.Fatalf("Gate forwarded caller-controlled team identity: %+v",receivedCommand)
	}
	status,err:=session.CallTool(context.Background(),&mcp.CallToolParams{Name:"team_status",Arguments:map[string]any{
		"owner_id":"spoof-owner","client_id":"spoof-client","session_id":"spoof-session","request_id":"team-test",
	}})
	if err!=nil || status.IsError { t.Fatalf("owner team_status failed: err=%v result=%#v",err,status) }
	if receivedStatus.OwnerID!="owner-a" || receivedStatus.ClientID!="owner-client" || receivedStatus.SessionID!="mcp-client:owner-client" {
		t.Fatalf("Gate forwarded caller-controlled status identity: %+v",receivedStatus)
	}

	worker:=Client{Name:"worker",ClientID:"worker-client",OwnerID:"owner-a",AgentID:"worker-a",Role:"researcher",AllowedTools:[]string{"team_command","team_status"}}
	workerHTTP:=httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return gate.buildServer(worker)},nil))
	t.Cleanup(workerHTTP.Close)
	workerClient:=mcp.NewClient(&mcp.Implementation{Name:"team-worker-test",Version:"test"},nil)
	workerSession,err:=workerClient.Connect(context.Background(),&mcp.StreamableClientTransport{Endpoint:workerHTTP.URL},nil)
	if err!=nil { t.Fatal(err) }
	t.Cleanup(func(){_ = workerSession.Close()})
	workerCall,workerErr:=workerSession.CallTool(context.Background(),&mcp.CallToolParams{Name:"team_command",Arguments:map[string]any{"instruction":"unauthorized","dispatch_mode":"broadcast"}})
	if workerErr==nil && (workerCall==nil || !workerCall.IsError) { t.Fatal("Worker role invoked owner-only team_command") }

	unbound:=Client{Name:"unbound-owner",ClientID:"unbound-client",Role:"commander",AllowedTools:[]string{"team_command"}}
	unboundHTTP:=httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request)*mcp.Server{return gate.buildServer(unbound)},nil))
	t.Cleanup(unboundHTTP.Close)
	unboundClient:=mcp.NewClient(&mcp.Implementation{Name:"unbound-team-test",Version:"test"},nil)
	unboundSession,err:=unboundClient.Connect(context.Background(),&mcp.StreamableClientTransport{Endpoint:unboundHTTP.URL},nil)
	if err!=nil { t.Fatal(err) }
	t.Cleanup(func(){_ = unboundSession.Close()})
	unboundCall,unboundErr:=unboundSession.CallTool(context.Background(),&mcp.CallToolParams{Name:"team_command",Arguments:map[string]any{"instruction":"no owner","dispatch_mode":"broadcast"}})
	if unboundErr==nil && (unboundCall==nil || !unboundCall.IsError) { t.Fatal("unbound commander invoked team_command without Owner ID") }
}
