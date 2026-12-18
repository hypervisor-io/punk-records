package hookcli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVerifyMCPAgainstInMemoryServer(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "punk-records", Version: "test"}, &mcp.ServerOptions{Instructions: "use it"})
	type out struct {
		Namespace string `json:"namespace"`
		Source    string `json:"source"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "whoami", Description: "who"},
		func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, out, error) {
			// Mirror the real server: the namespace resolves from the
			// client's advertised roots when present, else the default.
			//nolint:staticcheck // Keep MCP roots compatibility for existing clients during the deprecation window.
			roots, err := req.Session.ListRoots(ctx, nil)
			if err != nil {
				return nil, out{}, err
			}
			if len(roots.Roots) > 0 {
				return nil, out{Namespace: "agent-" + filepath.Base(roots.Roots[0].URI), Source: "roots"}, nil
			}
			return nil, out{Namespace: "agent-default", Source: "default"}, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	ts := httptest.NewServer(h)
	defer ts.Close()

	rep, err := VerifyMCP(context.Background(), ts.URL, "", "/srv/demo")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Namespace != "agent-demo" || rep.Source != "roots" || !rep.Instructions || len(rep.Tools) != 1 || rep.Tools[0] != "whoami" {
		t.Fatalf("report = %+v", rep)
	}
	if rep, err := VerifyMCP(context.Background(), ts.URL, "", ""); err != nil || rep.Namespace != "agent-default" || rep.Source != "default" {
		t.Fatalf("no cwd must fall back to the default namespace: %+v err=%v", rep, err)
	}
	if _, err := VerifyMCP(context.Background(), "http://127.0.0.1:1", "", ""); err == nil {
		t.Fatal("unreachable endpoint must error")
	}
}

func TestVerifyHTTPCallsNamespaceEndpoint(t *testing.T) {
	var gotAuth, gotCwd string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/agent/namespace" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotCwd = r.URL.Query().Get("cwd")
		_, _ = w.Write([]byte(`{"namespace":"agent-demo"}`))
	}))
	defer ts.Close()
	ns, err := VerifyHTTP(context.Background(), ts.URL, "prk_v", "/srv/demo")
	if err != nil || ns != "agent-demo" {
		t.Fatalf("ns=%q err=%v", ns, err)
	}
	if gotAuth != "Bearer prk_v" || gotCwd != "/srv/demo" {
		t.Fatalf("auth=%q cwd=%q", gotAuth, gotCwd)
	}
	if _, err := VerifyHTTP(context.Background(), "http://127.0.0.1:1", "", "/x"); err == nil {
		t.Fatal("unreachable server must error")
	}
}

func TestFileURI(t *testing.T) {
	if got := fileURI("/srv/demo"); got != "file:///srv/demo" {
		t.Fatalf("posix: %s", got)
	}
	if got := fileURI(`C:\work\repo`); got != "file:///C:/work/repo" && got != `file:///C:\work\repo` {
		t.Fatalf("windows: %s", got)
	}
}

func TestVerifyMCPRejectsUnresolvedWhoami(t *testing.T) {
	for _, isError := range []bool{true, false} {
		srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		srv.AddTool(&mcp.Tool{Name: "whoami", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: isError, Content: []mcp.Content{&mcp.TextContent{Text: "no namespace"}}}, nil
		})
		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
		_, err := VerifyMCP(context.Background(), ts.URL, "", "")
		ts.Close()
		if err == nil {
			t.Fatalf("accepted a whoami response without a namespace, isError=%v", isError)
		}
	}
}

func TestVerifyNamespaceAlignmentWarningsParameterizesClient(t *testing.T) {
	al := NamespaceAlignment{
		Dir:           "/repo",
		Captures:      []CaptureDestination{{Namespace: "agent-repo", Source: "path"}},
		Capture:       "agent-repo",
		CaptureSource: "path",
		MCPPin:        "agent-pin",
		Pinned:        true,
		Roots:         VerifyReport{Namespace: "agent-pin", Source: "header"},
		NoRoots:       VerifyReport{Namespace: "agent-pin", Source: "header"},
	}

	agWarnings := strings.Join(al.WarningsFor("antigravity"), "\n")
	if !strings.Contains(agWarnings, "punk connect antigravity --project") {
		t.Fatalf("expected parameterized client name in warning:\n%s", agWarnings)
	}
	if strings.Contains(agWarnings, "punk connect codex --project") {
		t.Fatalf("must not hardcode codex when client=antigravity:\n%s", agWarnings)
	}

	// Empty client defaults to codex for backwards compatibility.
	defaultWarnings := strings.Join(al.Warnings(), "\n")
	if !strings.Contains(defaultWarnings, "punk connect codex --project") {
		t.Fatalf("expected empty client to default to codex:\n%s", defaultWarnings)
	}

	// Client field on NamespaceAlignment is also honored by Warnings().
	al.Client = "antigravity"
	fieldWarnings := strings.Join(al.Warnings(), "\n")
	if !strings.Contains(fieldWarnings, "punk connect antigravity --project") {
		t.Fatalf("expected Client field to parameterize Warnings():\n%s", fieldWarnings)
	}
}
