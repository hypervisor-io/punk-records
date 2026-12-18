package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hypervisor-io/punk-records/internal/a2a"
	"github.com/hypervisor-io/punk-records/internal/store"
)

const (
	a2aPushTimeout       = 10 * time.Second
	a2aPushMaxRedirects  = 10
	a2aPushWorkers       = 4
	a2aPushQueueSize     = 128
	maxPushResponseDrain = 64 << 10
)

// a2aPushClient delivers push notifications; short timeout, SSRF-hardened,
// and bounded redirect handling.
var (
	a2aPushClient      = newA2APushClient(false, nil)
	a2aPushLocalClient = newA2APushClient(true, nil)
)

func (s *Server) httpPushClient() *http.Client {
	if s.pushClient != nil {
		return s.pushClient
	}
	if s.pushAllowLocal {
		return a2aPushLocalClient
	}
	return a2aPushClient
}

func newA2APushClient(allowLocal bool, lookup func(context.Context, string) ([]net.IPAddr, error)) *http.Client {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			var ips []net.IPAddr
			if ip := net.ParseIP(host); ip != nil {
				ips = []net.IPAddr{{IP: ip}}
			} else {
				ips, err = lookup(ctx, host)
				if err != nil {
					return nil, err
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("push dial: no addresses resolved for %q", host)
			}
			if !allowLocal {
				for _, a := range ips {
					if isBlockedPushIP(a.IP) {
						return nil, fmt.Errorf("push dial: blocked address %s for %q", a.IP, host)
					}
				}
			}
			var lastErr error
			for _, a := range ips {
				ipStr := a.IP.String()
				if a.Zone != "" {
					ipStr = ipStr + "%" + a.Zone
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipStr, port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("push dial failed for %q", host)
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Timeout:   a2aPushTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= a2aPushMaxRedirects {
				return errors.New("push redirect limit exceeded")
			}
			req.Header.Del("X-A2A-Notification-Token")
			if err := validatePushURL(req.URL.String(), allowLocal); err != nil {
				return err
			}
			orig := via[0].URL
			if strings.EqualFold(orig.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("push redirect from https to http rejected")
			}
			if !samePushOrigin(orig, req.URL) {
				return errors.New("cross-origin push redirect rejected")
			}
			return nil
		},
	}
}

func isBlockedPushIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if v4[0] == 0 {
			return true
		}
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		!ip.IsGlobalUnicast()
}

func validatePushURL(rawURL string, allowLocal bool) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid push url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("push url scheme must be http or https")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("push url host required")
	}
	if u.User != nil {
		return fmt.Errorf("push url must not embed credentials")
	}
	if !allowLocal {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return fmt.Errorf("push url host %q is not allowed", host)
		}
		if ip := net.ParseIP(host); ip != nil && isBlockedPushIP(ip) {
			return fmt.Errorf("push url address %s is not allowed", ip)
		}
	}
	return nil
}

func samePushOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePushPort(a) == effectivePushPort(b)
}

func effectivePushPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func redactPushConfig(cfg a2a.PushNotificationConfig) a2a.PushNotificationConfig {
	cfg.Token = ""
	return cfg
}

// ---- store (a2a_push_configs table) ----

func (s *Server) pushSet(ctx context.Context, taskID string, cfg a2a.PushNotificationConfig) (a2a.PushNotificationConfig, error) {
	if cfg.ID == "" {
		cfg.ID = randID("push")
	}
	_, err := s.db.ExecContext(ctx, s.db.Rebind(`
		INSERT INTO a2a_push_configs (task_id, config_id, url, token, created_at)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (task_id, config_id) DO UPDATE SET url = $3, token = $4`),
		taskID, cfg.ID, cfg.URL, cfg.Token, store.TimeToDB(time.Now()))
	return cfg, err
}

func (s *Server) pushList(ctx context.Context, taskID string) ([]a2a.PushNotificationConfig, error) {
	rows, err := s.db.QueryContext(ctx, s.db.Rebind(
		`SELECT config_id, url, token FROM a2a_push_configs WHERE task_id = $1 ORDER BY id`), taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []a2a.PushNotificationConfig
	for rows.Next() {
		var c a2a.PushNotificationConfig
		if err := rows.Scan(&c.ID, &c.URL, &c.Token); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Server) pushDelete(ctx context.Context, taskID, configID string) error {
	_, err := s.db.ExecContext(ctx, s.db.Rebind(
		`DELETE FROM a2a_push_configs WHERE task_id = $1 AND config_id = $2`), taskID, configID)
	return err
}

// ---- RPC handlers ----

func (s *Server) a2aPushSet(w http.ResponseWriter, r *http.Request, req a2a.Request) {
	if s.db == nil {
		writeRPCError(w, req.ID, a2a.ErrPushNotSupported, "push notifications not supported", nil)
		return
	}
	var p a2a.TaskPushNotificationConfig
	if err := json.Unmarshal(req.Params, &p); err != nil || p.TaskID == "" || p.PushNotificationConfig.URL == "" {
		writeRPCError(w, req.ID, a2a.ErrInvalidParams, "invalid params: taskId and pushNotificationConfig.url required", nil)
		return
	}
	if err := validatePushURL(p.PushNotificationConfig.URL, s.pushAllowLocal); err != nil {
		writeRPCError(w, req.ID, a2a.ErrInvalidParams, err.Error(), nil)
		return
	}
	if _, _, err := s.ledger.Get(r.Context(), p.TaskID); err != nil {
		writeRPCError(w, req.ID, a2a.ErrTaskNotFound, "task not found: "+p.TaskID, nil)
		return
	}
	cfg, err := s.pushSet(r.Context(), p.TaskID, p.PushNotificationConfig)
	if err != nil {
		writeRPCError(w, req.ID, a2a.ErrInternal, err.Error(), nil)
		return
	}
	writeRPCResult(w, req.ID, a2a.TaskPushNotificationConfig{TaskID: p.TaskID, PushNotificationConfig: redactPushConfig(cfg)})
}

func (s *Server) a2aPushGet(w http.ResponseWriter, r *http.Request, req a2a.Request) {
	if s.db == nil {
		writeRPCError(w, req.ID, a2a.ErrPushNotSupported, "push notifications not supported", nil)
		return
	}
	var p struct {
		ID                     string `json:"id"`
		PushNotificationConfID string `json:"pushNotificationConfigId"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.ID == "" {
		writeRPCError(w, req.ID, a2a.ErrInvalidParams, "invalid params: id required", nil)
		return
	}
	cfgs, err := s.pushList(r.Context(), p.ID)
	if err != nil {
		writeRPCError(w, req.ID, a2a.ErrInternal, err.Error(), nil)
		return
	}
	for _, c := range cfgs {
		if p.PushNotificationConfID == "" || c.ID == p.PushNotificationConfID {
			writeRPCResult(w, req.ID, a2a.TaskPushNotificationConfig{TaskID: p.ID, PushNotificationConfig: redactPushConfig(c)})
			return
		}
	}
	writeRPCError(w, req.ID, a2a.ErrTaskNotFound, "no push config for task", nil)
}

func (s *Server) a2aPushList(w http.ResponseWriter, r *http.Request, req a2a.Request) {
	if s.db == nil {
		writeRPCError(w, req.ID, a2a.ErrPushNotSupported, "push notifications not supported", nil)
		return
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.ID == "" {
		writeRPCError(w, req.ID, a2a.ErrInvalidParams, "invalid params: id required", nil)
		return
	}
	cfgs, err := s.pushList(r.Context(), p.ID)
	if err != nil {
		writeRPCError(w, req.ID, a2a.ErrInternal, err.Error(), nil)
		return
	}
	out := make([]a2a.TaskPushNotificationConfig, 0, len(cfgs))
	for _, c := range cfgs {
		out = append(out, a2a.TaskPushNotificationConfig{TaskID: p.ID, PushNotificationConfig: redactPushConfig(c)})
	}
	writeRPCResult(w, req.ID, out)
}

func (s *Server) a2aPushDelete(w http.ResponseWriter, r *http.Request, req a2a.Request) {
	if s.db == nil {
		writeRPCError(w, req.ID, a2a.ErrPushNotSupported, "push notifications not supported", nil)
		return
	}
	var p struct {
		ID                     string `json:"id"`
		PushNotificationConfID string `json:"pushNotificationConfigId"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.ID == "" || p.PushNotificationConfID == "" {
		writeRPCError(w, req.ID, a2a.ErrInvalidParams, "invalid params: id and pushNotificationConfigId required", nil)
		return
	}
	if err := s.pushDelete(r.Context(), p.ID, p.PushNotificationConfID); err != nil {
		writeRPCError(w, req.ID, a2a.ErrInternal, err.Error(), nil)
		return
	}
	writeRPCResult(w, req.ID, map[string]any{"deleted": true})
}

// ---- delivery ----

// StartA2APushDelivery subscribes to the bus and POSTs the A2A Task to every
// registered webhook when a task reaches a terminal state. Best-effort: delivery
// runs on a bounded worker pool off the bus subscriber goroutine, dropping with a
// warning log when full so slow webhooks cannot stall the bus.
func (s *Server) StartA2APushDelivery(ctx context.Context) {
	if s.db == nil || s.bus == nil {
		return
	}
	workers := s.pushWorkers
	if workers <= 0 {
		workers = a2aPushWorkers
	}
	qsize := s.pushQueueSize
	if qsize <= 0 {
		qsize = a2aPushQueueSize
	}
	events, cancel := s.bus.Subscribe()
	queue := make(chan string, qsize)
	for i := 0; i < workers; i++ {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case taskID, open := <-queue:
					if !open {
						return
					}
					s.deliverPush(ctx, taskID)
				}
			}
		}()
	}
	go func() {
		defer cancel()
		defer close(queue)
		for {
			select {
			case <-ctx.Done():
				return
			case e, open := <-events:
				if !open {
					return
				}
				if e.Kind != "task_status" || !a2a.StateFromLedger(e.Data["status"]).Terminal() {
					continue
				}
				select {
				case queue <- e.Key:
				default:
					if s.log != nil {
						s.log.Warn("a2a push queue full; dropping delivery", "task", e.Key)
					}
				}
			}
		}
	}()
}

func (s *Server) deliverPush(ctx context.Context, taskID string) {
	cfgs, err := s.pushList(ctx, taskID)
	if err != nil || len(cfgs) == 0 {
		return
	}
	tk, evs, err := s.ledger.Get(ctx, taskID)
	if err != nil {
		return
	}
	body, err := json.Marshal(a2a.TaskFromLedger(tk, evs, 0))
	if err != nil {
		return
	}
	client := s.httpPushClient()
	for _, c := range cfgs {
		if err := validatePushURL(c.URL, s.pushAllowLocal); err != nil {
			if s.log != nil {
				s.log.Warn("a2a push delivery blocked", "task", taskID, "url", c.URL, "err", err)
			}
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		if c.Token != "" {
			req.Header.Set("X-A2A-Notification-Token", c.Token)
		}
		resp, err := client.Do(req)
		if err != nil {
			if s.log != nil {
				s.log.Warn("a2a push delivery failed", "task", taskID, "url", c.URL, "err", err)
			}
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxPushResponseDrain))
		_ = resp.Body.Close()
	}
}
