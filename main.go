package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/http2"
)

const (
	version = "0.1.3"
	api     = "127.0.0.1:17861"
	panel   = "127.0.0.1:17862"
	gateway = "https://code.ylsagi.com"
	lite    = "X-Openai-Internal-Codex-Responses-Lite"
)

type Policy struct {
	Search, Auxiliary string
	TitleCache        bool
	StrictTTL         bool
}
type Bridge struct {
	media       *mediaHub
	origin, dir string
	client      *http.Client
	mu          sync.Mutex
	policy      Policy
	nextProbe   map[string]time.Time
	states      map[string]string
	metrics     *Metrics
	refs        map[string]reference
	limit       chan struct{}
}

func randomID() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func newBridge() *Bridge {
	t := &http.Transport{DialContext: (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, ClientSessionCache: tls.NewLRUClientSessionCache(16)},
		ForceAttemptHTTP2: true, MaxIdleConns: 32, MaxIdleConnsPerHost: 16, IdleConnTimeout: 120 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 15 * time.Minute}
	if h, err := http2.ConfigureTransports(t); err == nil {
		h.ReadIdleTimeout = 30 * time.Second
		h.PingTimeout = 10 * time.Second
	}
	return &Bridge{media: newHub(), origin: gateway, client: &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		policy: Policy{Search: "auto", Auxiliary: "auto"}, nextProbe: map[string]time.Time{}, states: map[string]string{}, metrics: newMetrics(), refs: map[string]reference{}, limit: make(chan struct{}, 24)}
}
func (b *Bridge) mode(key, policy string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return policy == "bridge" || policy == "auto" && time.Now().Before(b.nextProbe[key])
}
func (b *Bridge) observe(key string, missing bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if missing {
		b.nextProbe[key] = time.Now().Add(12 * time.Hour)
		b.states[key] = "兼容 · 12 小时后随请求复查"
	} else {
		delete(b.nextProbe, key)
		b.states[key] = "原生"
	}
}
func (b *Bridge) guard(admin bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := api
		if admin {
			host = panel
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Host != host || r.URL.IsAbs() || r.URL.RawPath != "" {
			http.Error(w, "local only", 403)
			return
		}
		if !admin && r.URL.Path == "/healthz" && r.Method == "GET" {
			io.WriteString(w, "ok")
			return
		}
		if admin {
			b.dashboard(w, r)
			return
		}
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "browser requests disabled", 403)
			return
		}
		if r.URL.Path == "/local/media" {
			b.media.poll(w, r)
			return
		}
		if !authorizedHeader(r.Header) {
			http.Error(w, "expected one YLS API key from Codex", 401)
			return
		}
		select {
		case b.limit <- struct{}{}:
			defer func() { <-b.limit }()
		default:
			http.Error(w, "busy", 503)
			return
		}
		b.proxy(w, r)
	})
}
func serve(ctx context.Context, b *Bridge) error {
	debug.SetMemoryLimit(96 << 20)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 3)
	var servers []*http.Server
	for _, addr := range []string{api, panel} {
		lc := net.ListenConfig{Control: exclusive}
		l, err := lc.Listen(ctx, "tcp4", addr)
		if err != nil {
			return err
		}
		defer l.Close()
		s := &http.Server{Handler: b.guard(addr == panel), ReadHeaderTimeout: 8 * time.Second, IdleTimeout: 100 * time.Second, MaxHeaderBytes: 96 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
		servers = append(servers, s)
		go func() { errs <- s.Serve(l) }()
	}
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		h := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: b.client.CheckRedirect}
		last := time.Now()
		bad := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				now := time.Now()
				if now.Unix()-last.Unix() > 25 {
					b.client.CloseIdleConnections()
				}
				last = now
				resp, err := h.Get("http://" + api + "/healthz")
				ok := false
				if err == nil {
					p, _ := io.ReadAll(io.LimitReader(resp.Body, 10))
					resp.Body.Close()
					ok = resp.StatusCode == 200 && string(p) == "ok"
				}
				if ok {
					bad = 0
				} else {
					bad++
				}
				if bad >= 3 {
					errs <- errHealth
					return
				}
			}
		}
	}()
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	for _, s := range servers {
		s.Close()
	}
	return nil
}
func writePrivate(path string, data []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}

// Each request owns its YLS credential. No global fallback and no account login token.
func authorizedHeader(h http.Header) bool {
	auth, keys := h.Values("Authorization"), h.Values("X-Api-Key")
	if len(auth)+len(keys) != 1 || len(h.Values("X-OpenAI-Actor-Authorization")) > 0 {
		return false
	}
	key := h.Get("X-Api-Key")
	if len(auth) == 1 {
		scheme, val, ok := strings.Cut(auth[0], " ")
		if !ok || !strings.EqualFold(scheme, "bearer") {
			return false
		}
		key = val
	}
	return len(key) >= 4 && !strings.ContainsAny(key, " \t\r\n,") && !strings.HasPrefix(key, "eyJ") && !strings.HasPrefix(key, "sess-") && !strings.HasPrefix(key, "sk-proj-") && !strings.HasPrefix(key, "sk-svcacct-")
}
func application(ctx context.Context, dir string) error {
	b := newBridge()
	b.dir = dir
	data, e := os.ReadFile(filepath.Join(dir, "settings.json"))
	if e == nil {
		if json.Unmarshal(data, &b.policy) != nil || !valid(b.policy) {
			return errSettings
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	return serve(ctx, b)
}
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd := "portable"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "portable", "serve":
		dir := os.Getenv("CODEXFIX_DIR")
		if dir == "" {
			root, err := os.UserConfigDir()
			if err != nil {
				return err
			}
			dir = filepath.Join(root, "CodexFix", "portable")
		}
		fmt.Println("CodexFix", version, "· http://"+panel+"/")
		return application(ctx, dir)
	case "help", "--help":
		fmt.Println("CodexFix", version, "| portable | service | video FILE | version")
		return nil
	case "version":
		fmt.Println("CodexFix", version)
		return nil
	case "service":
		return service(ctx)
	case "video":
		return video(ctx, os.Args[2:])
	}
	return errors.New("unknown command")
}
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, "CodexFix:", e)
		os.Exit(2)
	}
}
