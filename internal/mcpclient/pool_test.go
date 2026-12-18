package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type echoIn struct {
	Text string `json:"text" jsonschema:"text to echo"`
}
type echoOut struct {
	Echo string `json:"echo"`
}

func inMemorySession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "0.0.1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echo text back"},
		func(ctx context.Context, req *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, echoOut, error) {
			if in.Text == "explode" {
				return nil, echoOut{}, fmt.Errorf("boom")
			}
			return nil, echoOut{Echo: "echo:" + in.Text}, nil
		})

	st, ct := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	session, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestPoolNamespacingAndCall(t *testing.T) {
	p := NewPool(slog.New(slog.DiscardHandler))
	if err := p.AddSession(context.Background(), "fake", inMemorySession(t)); err != nil {
		t.Fatal(err)
	}

	tools := p.Tools()
	if len(tools) != 1 || tools[0].Name != "fake__echo" {
		t.Fatalf("tools = %+v", tools)
	}
	if len(tools[0].Schema) == 0 {
		t.Fatal("schema not propagated")
	}

	out, err := p.Call(context.Background(), "fake__echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "echo:hi") {
		t.Fatalf("out = %q", out)
	}

	if _, err := p.Call(context.Background(), "ghost__tool", nil); err == nil {
		t.Fatal("unknown tool accepted")
	}
	if _, err := p.Call(context.Background(), "fake__echo", json.RawMessage(`{"text":"explode"}`)); err == nil {
		t.Fatal("tool IsError not surfaced")
	}
}

func inMemorySessionWithTool(t *testing.T, toolName string) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-" + toolName, Version: "0.0.1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: toolName, Description: "test tool " + toolName},
		func(ctx context.Context, req *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, echoOut, error) {
			return nil, echoOut{Echo: toolName + ":" + in.Text}, nil
		})
	st, ct := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	session, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestAddSessionReplacesExistingSessionAndTools(t *testing.T) {
	p := NewPool(slog.New(slog.DiscardHandler))
	oldSess := inMemorySessionWithTool(t, "old_tool")
	otherSess := inMemorySessionWithTool(t, "keep_tool")

	if err := p.AddSession(context.Background(), "srv", oldSess); err != nil {
		t.Fatal(err)
	}
	if err := p.AddSession(context.Background(), "other", otherSess); err != nil {
		t.Fatal(err)
	}

	newSess := inMemorySessionWithTool(t, "new_tool")
	if err := p.AddSession(context.Background(), "srv", newSess); err != nil {
		t.Fatal(err)
	}

	tools := p.Tools()
	if len(tools) != 2 || tools[0].Name != "other__keep_tool" || tools[1].Name != "srv__new_tool" {
		t.Fatalf("tools after replacement = %+v", tools)
	}
	if _, err := p.Call(context.Background(), "srv__old_tool", nil); err == nil {
		t.Fatal("stale tool remained callable after session replacement")
	}
	out, err := p.Call(context.Background(), "srv__new_tool", json.RawMessage(`{"text":"ok"}`))
	if err != nil || !strings.Contains(out, "new_tool:ok") {
		t.Fatalf("new tool call = %q, %v", out, err)
	}
	// Old session should have been closed.
	if _, err := oldSess.ListTools(context.Background(), nil); err == nil {
		t.Fatal("old session remained open after replacement")
	}
}

func TestMCPHTTPClientBlocksCrossOriginAndDowngradeRedirects(t *testing.T) {
	var foreignSawAuth atomic.Bool
	var foreignHit atomic.Bool
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignHit.Store(true)
		if r.Header.Get("Authorization") != "" {
			foreignSawAuth.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer foreign.Close()

	// 1. Cross-origin HTTP -> HTTP redirect must be refused without leaking token.
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL+"/steal", http.StatusFound)
	}))
	defer origin.Close()

	hc, err := newMCPHTTPClient(origin.URL+"/mcp", "secret-tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	if hc.Timeout != 0 {
		t.Fatalf("Client.Timeout = %v, want 0 (must not kill MCP streams)", hc.Timeout)
	}
	if tr, ok := hc.Transport.(bearerTransport).base.(*http.Transport); !ok || tr.ResponseHeaderTimeout <= 0 {
		t.Fatalf("expected ResponseHeaderTimeout configured on base transport")
	}
	if _, err := hc.Get(origin.URL + "/mcp"); err == nil {
		t.Fatal("cross-origin redirect succeeded")
	}
	if foreignHit.Load() || foreignSawAuth.Load() {
		t.Fatalf("cross-origin target reached (hit=%v, sawAuth=%v)", foreignHit.Load(), foreignSawAuth.Load())
	}

	// 2. HTTPS -> HTTP downgrade redirect must be refused without leaking token.
	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL+"/downgrade", http.StatusFound)
	}))
	defer tlsOrigin.Close()

	tlsBase := tlsOrigin.Client().Transport.(*http.Transport).Clone()
	tlsBase.ResponseHeaderTimeout = 5 * time.Second
	tlsHC, err := newMCPHTTPClient(tlsOrigin.URL+"/mcp", "secret-tok", tlsBase)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tlsHC.Get(tlsOrigin.URL + "/mcp"); err == nil {
		t.Fatal("HTTPS->HTTP downgrade redirect succeeded")
	}
	if foreignHit.Load() || foreignSawAuth.Load() {
		t.Fatalf("downgraded target reached (hit=%v, sawAuth=%v)", foreignHit.Load(), foreignSawAuth.Load())
	}

	// 3. Same-origin redirect keeps working with bearer token.
	var sameOriginAuth string
	sameOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			http.Redirect(w, r, "/mcp/v2", http.StatusTemporaryRedirect)
			return
		}
		sameOriginAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer sameOrigin.Close()

	sameHC, err := newMCPHTTPClient(sameOrigin.URL+"/mcp", "secret-tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := sameHC.Get(sameOrigin.URL + "/mcp")
	if err != nil {
		t.Fatalf("same-origin redirect failed: %v", err)
	}
	_ = resp.Body.Close()
	if sameOriginAuth != "Bearer secret-tok" {
		t.Fatalf("same-origin auth = %q, want Bearer secret-tok", sameOriginAuth)
	}

	// 4. Direct bearerTransport.RoundTrip refuses mismatched scheme or host.
	origURL, _ := url.Parse("https://mcp.example.com/mcp")
	bt := bearerTransport{tok: "secret-tok", origin: origURL}
	for _, target := range []string{"http://mcp.example.com/mcp", "https://evil.example.com/mcp"} {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer leaked")
		if _, err := bt.RoundTrip(req); err == nil {
			t.Fatalf("RoundTrip allowed mismatched origin %s", target)
		}
	}
}
