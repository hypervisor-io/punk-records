package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/a2a"
	"github.com/hypervisor-io/punk-records/internal/bus"
)

func TestA2APushSSRFURLValidation(t *testing.T) {
	bad := []string{
		"",
		"file:///etc/passwd",
		"ftp://example.com/hook",
		"gopher://example.com:70/1",
		"https:///missing-host",
		"https://user:pass@hook.example/a2a",
		"http://localhost/hook",
		"https://sub.localhost:8443/hook",
		"http://127.0.0.1:8080/hook",
		"http://[::1]/hook",
		"http://[::ffff:127.0.0.1]/hook",
		"http://10.0.0.1/hook",
		"http://172.16.0.5/hook",
		"http://192.168.1.10/hook",
		"http://[fc00::1]/hook",
		"http://169.254.169.254/latest/meta-data",
		"http://[fe80::1]/hook",
		"http://224.0.0.1/hook",
		"http://0.0.0.0/hook",
		"http://0.1.2.3/hook",
		"http://[::]/hook",
	}
	for _, u := range bad {
		if err := validatePushURL(u, false); err == nil {
			t.Errorf("validatePushURL(%q, false) succeeded, want error", u)
		}
	}
	for _, u := range []string{"https://hook.example/a2a", "HTTP://hook.example:8080/a2a"} {
		if err := validatePushURL(u, false); err != nil {
			t.Errorf("validatePushURL(%q, false) = %v, want nil", u, err)
		}
	}

	// RPC MethodPushConfigSet rejects SSRF URLs with ErrInvalidParams.
	s := a2aServer(t)
	t.Cleanup(s.Close)
	res, _ := callA2A(t, s, a2a.MethodMessageSend, a2a.SendMessageParams{Message: textMessage("ssrf check")})
	var tk a2a.Task
	_ = json.Unmarshal(res, &tk)
	for _, u := range []string{"http://127.0.0.1:9999/hook", "http://169.254.169.254/latest", "file:///etc/passwd", "http://localhost/x"} {
		_, rerr := callA2A(t, s, a2a.MethodPushConfigSet, a2a.TaskPushNotificationConfig{
			TaskID: tk.ID, PushNotificationConfig: a2a.PushNotificationConfig{URL: u},
		})
		if rerr == nil || rerr.Code != a2a.ErrInvalidParams {
			t.Fatalf("MethodPushConfigSet(%q) = %+v, want ErrInvalidParams", u, rerr)
		}
	}
}

func TestA2APushDialContextBlocksDNSRebindingAndPrivateIPs(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Production default client refuses literal loopback without even hitting handler.
	if _, err := a2aPushClient.Post(srv.URL, "application/json", strings.NewReader("{}")); err == nil {
		t.Fatal("default a2aPushClient connected to loopback httptest.Server, want blocked")
	}
	if hits.Load() != 0 {
		t.Fatalf("loopback server hit %d times, want 0", hits.Load())
	}

	// Simulated DNS rebinding: hostname passes URL check, resolves to loopback or IMDS/private at DialContext.
	portIdx := strings.LastIndex(srv.URL, ":")
	port := srv.URL[portIdx:]
	for _, resolved := range [][]net.IPAddr{
		{{IP: net.ParseIP("127.0.0.1")}},
		{{IP: net.ParseIP("169.254.169.254")}},
		{{IP: net.ParseIP("10.0.0.2")}},
		{{IP: net.ParseIP("::1")}},
		{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("127.0.0.1")}},
	} {
		addrs := resolved
		cl := newA2APushClient(false, func(context.Context, string) ([]net.IPAddr, error) {
			return addrs, nil
		})
		req, err := http.NewRequest(http.MethodPost, "http://rebind.example"+port+"/hook", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Do(req); err == nil {
			t.Fatalf("rebind lookup %v was not blocked at DialContext", addrs)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("rebind attempts reached handler %d times, want 0", hits.Load())
	}
}

func TestA2APushRedirectProtection(t *testing.T) {
	// 1. Cross-origin redirect must be rejected.
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	cl := newA2APushClient(true, nil)
	req, _ := http.NewRequest(http.MethodPost, redirector.URL+"/start", strings.NewReader("{}"))
	req.Header.Set("X-A2A-Notification-Token", "secret-tok")
	if _, err := cl.Do(req); err == nil {
		t.Fatal("cross-origin redirect succeeded, want error")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("cross-origin target received %d requests, want 0", targetHits.Load())
	}

	// 2. HTTPS -> HTTP downgrade redirect must be rejected even on same host/port check.
	downgrade := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+r.Host+"/downgraded", http.StatusFound)
	}))
	defer downgrade.Close()
	tlsCl := newA2APushClient(true, nil)
	tlsCl.Transport.(*http.Transport).TLSClientConfig = downgrade.Client().Transport.(*http.Transport).TLSClientConfig
	dreq, _ := http.NewRequest(http.MethodPost, downgrade.URL+"/start", strings.NewReader("{}"))
	dreq.Header.Set("X-A2A-Notification-Token", "secret-tok")
	if _, err := tlsCl.Do(dreq); err == nil {
		t.Fatal("HTTPS -> HTTP downgrade redirect succeeded, want error")
	}

	// 3. Same-origin redirect strips X-A2A-Notification-Token.
	var gotDestToken atomic.Value
	gotDestToken.Store("unset")
	sameOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/dest", http.StatusTemporaryRedirect)
			return
		}
		gotDestToken.Store(r.Header.Get("X-A2A-Notification-Token"))
		w.WriteHeader(http.StatusOK)
	}))
	defer sameOrigin.Close()
	sreq, _ := http.NewRequest(http.MethodPost, sameOrigin.URL+"/start", strings.NewReader("{}"))
	sreq.Header.Set("X-A2A-Notification-Token", "secret-tok")
	resp, err := cl.Do(sreq)
	if err != nil {
		t.Fatalf("same-origin redirect failed: %v", err)
	}
	_ = resp.Body.Close()
	if got := gotDestToken.Load().(string); got != "" {
		t.Fatalf("X-A2A-Notification-Token leaked across redirect: %q", got)
	}
}

func TestA2APushTokenRedactedOnGetListSetButSentOnDelivery(t *testing.T) {
	received := make(chan string, 1)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("X-A2A-Notification-Token")
		_, _ = io.WriteString(w, strings.Repeat("ok", 100))
	}))
	defer hookSrv.Close()

	s := a2aServer(t)
	t.Cleanup(s.Close)
	s.pushAllowLocal = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartA2APushDelivery(ctx)

	res, _ := callA2A(t, s, a2a.MethodMessageSend, a2a.SendMessageParams{Message: textMessage("redact me")})
	var tk a2a.Task
	_ = json.Unmarshal(res, &tk)

	setRaw, rerr := callA2A(t, s, a2a.MethodPushConfigSet, a2a.TaskPushNotificationConfig{
		TaskID: tk.ID,
		PushNotificationConfig: a2a.PushNotificationConfig{
			URL: hookSrv.URL + "/hook", Token: "super-secret-tok",
		},
	})
	if rerr != nil {
		t.Fatalf("push set error: %+v", rerr)
	}
	if strings.Contains(string(setRaw), "super-secret-tok") {
		t.Fatalf("push set response leaked token: %s", setRaw)
	}
	var setCfg a2a.TaskPushNotificationConfig
	_ = json.Unmarshal(setRaw, &setCfg)

	getRaw, rerr := callA2A(t, s, a2a.MethodPushConfigGet, map[string]string{
		"id": tk.ID, "pushNotificationConfigId": setCfg.PushNotificationConfig.ID,
	})
	if rerr != nil {
		t.Fatalf("push get error: %+v", rerr)
	}
	if strings.Contains(string(getRaw), "super-secret-tok") {
		t.Fatalf("push get response leaked token: %s", getRaw)
	}

	listRaw, rerr := callA2A(t, s, a2a.MethodPushConfigList, map[string]string{"id": tk.ID})
	if rerr != nil {
		t.Fatalf("push list error: %+v", rerr)
	}
	if strings.Contains(string(listRaw), "super-secret-tok") {
		t.Fatalf("push list response leaked token: %s", listRaw)
	}

	// Delivery still uses the stored token in X-A2A-Notification-Token.
	if _, rerr := callA2A(t, s, a2a.MethodTasksCancel, a2a.TaskIDParams{ID: tk.ID}); rerr != nil {
		t.Fatalf("cancel error: %+v", rerr)
	}
	select {
	case tok := <-received:
		if tok != "super-secret-tok" {
			t.Fatalf("delivered token = %q, want super-secret-tok", tok)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("webhook delivery timed out")
	}
}

func TestA2APushNonBlockingDeliveryAndQueueOverflow(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var delivered atomic.Int32
	slowHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		<-release
		delivered.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowHook.Close()

	var logMu sync.Mutex
	var logBuf bytes.Buffer
	s := a2aServer(t)
	t.Cleanup(s.Close)
	s.log = slog.New(slog.NewTextHandler(&syncWriter{mu: &logMu, w: &logBuf}, nil))
	s.pushAllowLocal = true
	s.pushWorkers = 1
	s.pushQueueSize = 2

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartA2APushDelivery(ctx)

	// Create one task pointing at the slow webhook.
	res, _ := callA2A(t, s, a2a.MethodMessageSend, a2a.SendMessageParams{Message: textMessage("slow")})
	var tk a2a.Task
	_ = json.Unmarshal(res, &tk)
	if _, rerr := callA2A(t, s, a2a.MethodPushConfigSet, a2a.TaskPushNotificationConfig{
		TaskID: tk.ID, PushNotificationConfig: a2a.PushNotificationConfig{URL: slowHook.URL},
	}); rerr != nil {
		t.Fatalf("set hook: %+v", rerr)
	}

	// Trigger the single worker and wait until it blocks inside slowHook.
	s.bus.Publish(bus.Event{Kind: "task_status", Key: tk.ID, Data: map[string]string{"status": "completed"}})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker never called webhook")
	}

	// Now publish several terminal events while the worker is hung: Publish
	// returns immediately (non-blocking), and excess events drop cleanly.
	begin := time.Now()
	for i := 0; i < 12; i++ {
		s.bus.Publish(bus.Event{Kind: "task_status", Key: tk.ID, Data: map[string]string{"status": "completed"}})
	}
	if elapsed := time.Since(begin); elapsed > 200*time.Millisecond {
		t.Fatalf("bus.Publish took %s while webhook blocked", elapsed)
	}
	// Give subscriber goroutine a moment to fill queue(2) and drop overflow.
	deadline := time.Now().Add(2 * time.Second)
	for {
		logMu.Lock()
		logged := logBuf.String()
		logMu.Unlock()
		if strings.Contains(logged, "a2a push queue full") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected queue-full warning log, got %q", logged)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	cancel()
}

type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (sw *syncWriter) Write(p []byte) (int, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.w.Write(p)
}
