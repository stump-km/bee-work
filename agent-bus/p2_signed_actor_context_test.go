package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func signBusActorTestRequest(req *http.Request,token string,actor busActorClaims){
	body,_:=io.ReadAll(req.Body)
	_ = req.Body.Close()
	req.Body=io.NopCloser(bytes.NewReader(body))
	req.ContentLength=int64(len(body))
	hash:=sha256.Sum256(body)
	actor.Method=req.Method
	actor.RequestURI=req.URL.RequestURI()
	actor.Timestamp=fmt.Sprintf("%d",time.Now().Unix())
	actor.BodySHA256=hex.EncodeToString(hash[:])
	payload,_:=json.Marshal(actor)
	mac:=hmac.New(sha256.New,actorSigningKey(token))
	_,_=mac.Write(payload)
	req.Header.Set("Authorization","Bearer "+token)
	req.Header.Set("X-Bee-Actor-Client-ID",actor.ClientID)
	req.Header.Set("X-Bee-Actor-Agent-ID",actor.AgentID)
	req.Header.Set("X-Bee-Actor-Owner-ID",actor.OwnerID)
	req.Header.Set("X-Bee-Actor-Role",actor.Role)
	req.Header.Set("X-Bee-Actor-Timestamp",actor.Timestamp)
	req.Header.Set("X-Bee-Actor-Nonce",actor.Nonce)
	req.Header.Set("X-Bee-Actor-Body-SHA256",actor.BodySHA256)
	req.Header.Set("X-Bee-Actor-Signature",hex.EncodeToString(mac.Sum(nil)))
}

func TestSignedActorContextRequiredAndBoundToRequestBody(t *testing.T){
	const token="internal-bus-token"
	const body=`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"post_task","arguments":{"owner_id":"owner-a"}}}`
	actor:=busActorClaims{ClientID:"gate-client",AgentID:"",OwnerID:"owner-a",Role:"commander",Nonce:"nonce-valid-request-0001"}
	var got busActorClaims
	handler:=bearerAuthMiddleware(token,signedActorAuthMiddleware(token,http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		var ok bool
		got,ok=actorFromContext(r.Context())
		if !ok{http.Error(w,"actor context missing",http.StatusInternalServerError);return}
		payload,_:=io.ReadAll(r.Body)
		if string(payload)!=body{http.Error(w,"request body was not restored",http.StatusInternalServerError);return}
		w.WriteHeader(http.StatusNoContent)
	})))

	valid:=httptest.NewRequest(http.MethodPost,"/mcp",strings.NewReader(body))
	signBusActorTestRequest(valid,token,actor)
	validRec:=httptest.NewRecorder()
	handler.ServeHTTP(validRec,valid)
	if validRec.Code!=http.StatusNoContent{t.Fatalf("valid signed request status=%d body=%s",validRec.Code,validRec.Body.String())}
	if got.ClientID!="gate-client"||got.OwnerID!="owner-a"||got.Role!="commander"{t.Fatalf("trusted actor claims mismatch: %+v",got)}

	missing:=httptest.NewRequest(http.MethodPost,"/mcp",strings.NewReader(body))
	missing.Header.Set("Authorization","Bearer "+token)
	missingRec:=httptest.NewRecorder()
	handler.ServeHTTP(missingRec,missing)
	if missingRec.Code!=http.StatusUnauthorized{t.Fatalf("unsigned request status=%d, want 401",missingRec.Code)}

	tampered:=httptest.NewRequest(http.MethodPost,"/mcp",strings.NewReader(body))
	tamperActor:=actor
	tamperActor.Nonce="nonce-tampered-request-0002"
	signBusActorTestRequest(tampered,token,tamperActor)
	tamperedBody:=strings.Replace(body,"owner-a","owner-b",1)
	tampered.Body=io.NopCloser(strings.NewReader(tamperedBody))
	tampered.ContentLength=int64(len(tamperedBody))
	tamperedRec:=httptest.NewRecorder()
	handler.ServeHTTP(tamperedRec,tampered)
	if tamperedRec.Code!=http.StatusUnauthorized{t.Fatalf("tampered request status=%d, want 401",tamperedRec.Code)}

	replay:=httptest.NewRequest(http.MethodPost,"/mcp",strings.NewReader(body))
	signBusActorTestRequest(replay,token,actor)
	replayRec:=httptest.NewRecorder()
	handler.ServeHTTP(replayRec,replay)
	if replayRec.Code!=http.StatusUnauthorized{t.Fatalf("replayed nonce status=%d, want 401",replayRec.Code)}
}
