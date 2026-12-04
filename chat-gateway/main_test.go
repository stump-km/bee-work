package main

import (
    "crypto/sha256"
    "encoding/hex"
    "net/http"
    "net/http/httptest"
    "testing"
)

func testSessionID(cookie string) string {
    sum := sha256.Sum256([]byte(cookie))
    return "web:" + hex.EncodeToString(sum[:])[:16]
}

func requestJob(t *testing.T, handler http.Handler, cookie string) *httptest.ResponseRecorder {
    t.Helper()
    req := httptest.NewRequest(http.MethodGet, "/api/jobs/job-owned-by-a", nil)
    if cookie != "" {
        req.AddCookie(&http.Cookie{Name: "sid", Value: cookie})
    }
    response := httptest.NewRecorder()
    handler.ServeHTTP(response, req)
    return response
}

func TestJobEndpointIsSessionIsolated(t *testing.T) {
    cookieA := "session-cookie-a"
    cookieB := "session-cookie-b"
    gateway := &Gateway{
        jobs: map[string]*Job{
            "job-owned-by-a": {
                ID: "job-owned-by-a", Status: "done", Reply: "private result",
                SessionID: testSessionID(cookieA),
            },
        },
    }
    web := &Web{
        g: gateway,
        sessions: map[string]bool{cookieA: true, cookieB: true},
    }
    handler := web.routes()

    own := requestJob(t, handler, cookieA)
    if own.Code != http.StatusOK {
        t.Fatalf("owner status = %d, want 200; body=%s", own.Code, own.Body.String())
    }

    foreign := requestJob(t, handler, cookieB)
    if foreign.Code != http.StatusNotFound {
        t.Fatalf("foreign session status = %d, want 404; body=%s", foreign.Code, foreign.Body.String())
    }

    anonymous := requestJob(t, handler, "")
    if anonymous.Code != http.StatusUnauthorized {
        t.Fatalf("anonymous status = %d, want 401; body=%s", anonymous.Code, anonymous.Body.String())
    }
}
