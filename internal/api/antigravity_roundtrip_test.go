package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/hypervisor-io/punk-records/internal/hookcli"
	"github.com/hypervisor-io/punk-records/internal/memory"
)

// TestAntigravityHookRoundTripsThroughServerContract is Antigravity's
// analog of TestCursorHookRoundTripsThroughServerContract, but drives the
// FULL hookcli.RunFromAntigravity entry point (stdin -> translate ->
// forward -> reply) against a real httptest.Server wrapping this
// package's own Server.Router() - the exact handleAgentHook and
// handleAgentContext handlers a production deployment would run - rather
// than calling a translator function and hand-POSTing its output. Unlike
// Cursor (whose translator is reachable through the shared
// hookcli.Normalize/RunFrom dispatch), Antigravity is wired through its
// own RunFromAntigravity entry point (see that function's doc comment in
// hookcli.go for why), so this test exercises that entire path end to
// end, not just translateAntigravity's output shape.
//
// For each wired event this proves: (1) the real handleAgentHook accepts
// the translated envelope and stores it under the exact key/namespace its
// own key-construction logic would produce (not a separately-hardcoded
// guess), and (2) content that matters (stepIdx, terminationReason,
// fullyIdle) survives translation into the stored fact body.
func TestAntigravityHookRoundTripsThroughServerContract(t *testing.T) {
	srv := testServer(t)
	httpSrv := httptest.NewServer(srv.Router())
	defer httpSrv.Close()

	cases := []struct {
		name             string
		event            string
		raw              string
		wantKeySuffix    string
		wantBodyContains []string
	}{
		{
			name:          "sessionStart",
			event:         "SessionStart",
			raw:           `{"hookEventName":"SessionStart","conversationId":"conv-agrt-1","cwd":"/home/u/agrtproj","workspacePaths":["/home/u/agrtproj"]}`,
			wantKeySuffix: "/start",
		},
		{
			name:          "sessionStartViaHookEventName",
			event:         "",
			raw:           `{"hookEventName":"SessionStart","conversationId":"conv-agrt-1b","workspacePaths":["/home/u/agrtproj"]}`,
			wantKeySuffix: "/start",
		},
		{
			name:             "preInvocationUserPromptSubmit",
			event:            "PreInvocation",
			raw:              `{"invocationNum":0,"initialNumSteps":0,"lastUserInput":"implement session start hook","conversationId":"conv-agrt-prompt","workspacePaths":["/home/u/agrtproj"]}`,
			wantBodyContains: []string{"implement session start hook"},
		},
		{
			name:             "postToolUseLegacy",
			event:            "PostToolUse",
			raw:              `{"stepIdx":9,"error":"","conversationId":"conv-agrt-2","workspacePaths":["/home/u/agrtproj"]}`,
			wantKeySuffix:    "/tool-step9",
			wantBodyContains: []string{"stepIdx", "9", "AntigravityStep"},
		},
		{
			name:             "postToolUseToolCall",
			event:            "",
			raw:              `{"hookEventName":"PostToolUse","toolCall":{"id":"toolu_99","name":"run_command","args":{"CommandLine":"go test"}},"stepIdx":9,"error":"","conversationId":"conv-agrt-2c","cwd":"/home/u/agrtproj","workspacePaths":["/other"]}`,
			wantKeySuffix:    "/tool-toolu_99",
			wantBodyContains: []string{"run_command", "go test"},
		},
		{
			name:             "postToolUseWithError",
			event:            "PostToolUse",
			raw:              `{"stepIdx":10,"error":"exit status 1: round trip failure","conversationId":"conv-agrt-2b","workspacePaths":["/home/u/agrtproj"]}`,
			wantKeySuffix:    "/tool-step10",
			wantBodyContains: []string{"round trip failure", "AntigravityStep"},
		},
		{
			name:             "stop",
			event:            "Stop",
			raw:              `{"executionNum":1,"terminationReason":"model_stop","fullyIdle":true,"conversationId":"conv-agrt-3","workspacePaths":["/home/u/agrtproj"]}`,
			wantKeySuffix:    "/stop",
			wantBodyContains: []string{"model_stop", "fullyIdle=true"},
		},
		{
			name:             "stopWithError",
			event:            "Stop",
			raw:              `{"executionNum":2,"terminationReason":"error","error":"round trip system error","fullyIdle":true,"conversationId":"conv-agrt-3b","workspacePaths":["/home/u/agrtproj"]}`,
			wantKeySuffix:    "/stop",
			wantBodyContains: []string{"terminationReason=error", "fullyIdle=true", "error=round trip system error"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errw bytes.Buffer
			if err := hookcli.RunFromAntigravity(tc.event, strings.NewReader(tc.raw), httpSrv.URL, "", &out, &errw); err != nil {
				t.Fatalf("RunFromAntigravity: %v", err)
			}

			var native struct {
				ConversationID string   `json:"conversationId"`
				CWD            string   `json:"cwd"`
				WorkspacePaths []string `json:"workspacePaths"`
				StepIdx        int      `json:"stepIdx"`
			}
			if err := json.Unmarshal([]byte(tc.raw), &native); err != nil {
				t.Fatalf("test setup: native payload not decodable: %v", err)
			}
			sid := sanitizeID(native.ConversationID)
			cwd := native.CWD
			if cwd == "" && len(native.WorkspacePaths) > 0 {
				cwd = native.WorkspacePaths[0]
			}
			ns := AgentNamespace(cwd)

			var facts []memory.Fact
			var err error
			if tc.wantKeySuffix != "" {
				wantKey := "/agent-sessions/" + sid + tc.wantKeySuffix
				facts, err = srv.mem.Recall(context.Background(), ns, wantKey, 1)
				if err != nil || len(facts) != 1 {
					t.Fatalf("stored fact not recallable at %s%s: %v %v (stderr: %s)", ns, wantKey, facts, err, errw.String())
				}
				if facts[0].Key != wantKey {
					t.Fatalf("recalled fact key = %q, want %q", facts[0].Key, wantKey)
				}
			} else {
				// PreInvocation -> UserPromptSubmit stores under /agent-sessions/<sid>/prompt-<pid>.
				facts, err = srv.mem.Recall(context.Background(), ns, "/agent-sessions/"+sid+"/prompt-", 5)
				if err != nil || len(facts) != 1 {
					t.Fatalf("stored prompt fact not recallable under %s/agent-sessions/%s/prompt-: %v %v (stderr: %s)", ns, sid, facts, err, errw.String())
				}
			}
			if facts[0].SourceRef != "antigravity" {
				t.Fatalf("SourceRef = %q, want antigravity", facts[0].SourceRef)
			}
			for _, want := range tc.wantBodyContains {
				if !strings.Contains(facts[0].Body, want) {
					t.Fatalf("fact body missing %q: %q", want, facts[0].Body)
				}
			}
		})
	}
	_ = strconv.Itoa(0)
}

// TestAntigravityHookRoundTripInjectsContextOnSessionStart proves the
// SessionStart -> context-injection path end to end: a fact seeded
// through the real server beforehand must come back inside the driver's
// injectSteps[0].systemMessage.systemMessage.
func TestAntigravityHookRoundTripInjectsContextOnSessionStart(t *testing.T) {
	srv := testServer(t)
	httpSrv := httptest.NewServer(srv.Router())
	defer httpSrv.Close()

	const cwd = "/home/u/agrtinjectproj"
	const sentinel = "antigravity round trip context injection sentinel fact 7c1d4e"
	if _, err := srv.mem.Write(context.Background(), memory.WriteInput{
		Namespace:  AgentNamespace(cwd),
		Key:        "/decisions/agrt-context",
		Body:       sentinel,
		Author:     "test",
		Writer:     "test",
		Importance: 0.8,
	}); err != nil {
		t.Fatal(err)
	}

	const raw = `{"hookEventName":"SessionStart","conversationId":"conv-agrt-inject","cwd":"` + cwd + `","workspacePaths":["` + cwd + `"]}`
	var out, errw bytes.Buffer
	if err := hookcli.RunFromAntigravity("SessionStart", strings.NewReader(raw), httpSrv.URL, "", &out, &errw); err != nil {
		t.Fatal(err)
	}

	var result struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("stdout not valid injectSteps JSON: %v: %s (stderr: %s)", err, out.String(), errw.String())
	}
	if len(result.InjectSteps) != 1 {
		t.Fatalf("expected exactly one injected step, got %d: %s", len(result.InjectSteps), out.String())
	}
	if !strings.Contains(result.InjectSteps[0].SystemMessage.SystemMessage, sentinel) {
		t.Fatalf("expected injected context to contain the seeded sentinel fact, got: %q", result.InjectSteps[0].SystemMessage.SystemMessage)
	}
}
