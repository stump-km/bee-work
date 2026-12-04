package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestFrontDoorAuditNeverRecordsBearerOrRequestPayloadSecrets(t *testing.T) {
	var auditLog bytes.Buffer
	registry:=&RegistryStore{path:filepath.Join(t.TempDir(),"clients.json")}
	if err:=registry.Upsert(Client{
		Name:"owner-console",ClientID:"owner-client",OwnerID:"owner-a",
		TokenHash:hashToken("bearer-secret-value"),Role:"commander",
		AllowedTools:[]string{"post_task"},
	});err!=nil{t.Fatal(err)}
	gate:=&Gate{registry:registry,audit:&Audit{out:&auditLog}}
	next:=http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){w.WriteHeader(http.StatusNoContent)})
	handler:=gate.authAudit(next)
	body:=`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"post_task","arguments":{"payload":"task-body-secret","owner_id":"spoof-owner","task_id":"task-123","session_id":"session-123","artifact_key":"artifact-123"}}}`
	req:=httptest.NewRequest(http.MethodPost,"/mcp",strings.NewReader(body))
	req.Header.Set("Authorization","Bearer bearer-secret-value")
	rec:=httptest.NewRecorder()
	handler.ServeHTTP(rec,req)
	if rec.Code!=http.StatusNoContent{t.Fatalf("authenticated request status=%d",rec.Code)}
	logged:=auditLog.String()
	for _,secret:=range []string{"bearer-secret-value","task-body-secret","spoof-owner"}{
		if strings.Contains(logged,secret){t.Fatalf("audit log leaked %q: %s",secret,logged)}
	}
	for _,safe:=range []string{"owner-client","tools/call","post_task","status=204"}{
		if !strings.Contains(logged,safe){t.Fatalf("audit log omitted safe metadata %q: %s",safe,logged)}
	}
	var event AuditEvent
	if err:=json.Unmarshal([]byte(strings.TrimSpace(logged)),&event);err!=nil{t.Fatalf("audit record is not structured JSON: %v (%s)",err,logged)}
	if event.EventID==""||event.EventType!="front_door_request"||event.OccurredAt==""||event.RequestID==""{t.Fatalf("audit event lacks identity/time/correlation fields: %+v",event)}
	if event.ActorClientID!="owner-client"||event.OwnerID!="owner-a"{t.Fatalf("audit actor binding is incorrect: %+v",event)}
	if event.SessionID!="session-123"||event.TaskID!="task-123"||event.ArtifactKey!="artifact-123"{t.Fatalf("audit event omitted resource identifiers: %+v",event)}
	if event.Decision!="allow"||event.ReasonCode!=""||event.Status!=http.StatusNoContent{t.Fatalf("audit decision/status is incorrect: %+v",event)}

}

func TestOAuthAuditNeverRecordsClientSecretOrToken(t *testing.T) {
	var auditLog bytes.Buffer
	store,access,_:=newOAuthRevocationTestStore(t)
	gate:=&Gate{oauth:store,audit:&Audit{out:&auditLog}}
	handler:=gate.oauthAudit(gate.handleRevoke)
	form:=url.Values{"client_id":{"oauth-client-1"},"client_secret":{"client-secret"},"token":{access}}
	req:=httptest.NewRequest(http.MethodPost,"/revoke",strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type","application/x-www-form-urlencoded")
	rec:=httptest.NewRecorder()
	handler.ServeHTTP(rec,req)
	if rec.Code!=http.StatusOK{t.Fatalf("revoke status=%d body=%s",rec.Code,rec.Body.String())}
	logged:=auditLog.String()
	for _,secret:=range []string{"client-secret",access,"refresh-secret"}{
		if strings.Contains(logged,secret){t.Fatalf("OAuth audit log leaked %q: %s",secret,logged)}
	}
	if !strings.Contains(logged,"/revoke")||!strings.Contains(logged,"oauth"){
		t.Fatalf("OAuth audit log omitted safe route metadata: %s",logged)
	}
	var event AuditEvent
	if err:=json.Unmarshal([]byte(strings.TrimSpace(logged)),&event);err!=nil{t.Fatalf("OAuth audit record is not structured JSON: %v (%s)",err,logged)}
	if event.EventType!="oauth_request"||event.ActorClientID!="oauth-client-1"||event.Decision!="allow"||event.Status!=http.StatusOK{t.Fatalf("OAuth audit event fields are incomplete: %+v",event)}

}
