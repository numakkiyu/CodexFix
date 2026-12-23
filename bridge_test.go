package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

func fixture(t *testing.T, h http.HandlerFunc) *Bridge {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	b := newBridge()
	b.origin = srv.URL
	return b
}
func invoke(b *Bridge, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Host = api
	r.Header.Set("Authorization", "Bearer local-only")
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	b.guard(false).ServeHTTP(w, r)
	return w
}

const payload = `{ "model":"gpt-6.3-astra", "input":[{"type":"compaction","encrypted_content":"FAKE_SECRET"},{"type":"compaction_trigger"}],"reasoning":{"context":"all_turns","effort":"high"},"prompt_cache_key":"test-only","huge":9007199254740993 }`
const result = `{"type":"response.completed","response":{"model":"gpt-6.3-astra","status":"completed","usage":{"input_tokens":100,"output_tokens":5,"input_tokens_details":{"cached_tokens":95}}}}`

func TestTransparent(t *testing.T) {
	enc, _ := zstd.NewWriter(nil)
	defer enc.Close()
	for _, encoding := range []string{"", "zstd"} {
		wire := payload
		if encoding != "" {
			wire = string(enc.EncodeAll([]byte(payload), nil))
		}
		stream := ": hello\r\n\r\ndata: " + result + "\r\n\r\ndata: [DONE]\n\n"
		b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			got, _ := io.ReadAll(r.Body)
			if string(got) != wire || r.Header.Get(lite) != "true" || r.Header.Get("Content-Encoding") != encoding || r.Header.Get("Cookie") != "" || r.Header.Get("ChatGPT-Account-Id") != "" || r.Header.Get("Authorization") != "Bearer local-only" || r.Header.Get("X-Codex-Turn-State") != "keep" {
				t.Error("request changed or leaked auth")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Set-Cookie", "blocked")
			for _, c := range []byte(stream) {
				w.Write([]byte{c})
			}
		})
		w := invoke(b, "/codex/responses", wire, lite, "true", "Content-Encoding", encoding, "Cookie", "private", "ChatGPT-Account-Id", "private", "X-Codex-Turn-State", "keep")
		if w.Code != 200 || w.Body.String() != stream || !w.Flushed || w.Header().Get("Set-Cookie") != "" {
			t.Fatal("stream changed")
		}
		e := b.metrics.History[0]
		if e.Cached != 95 || !e.Compact || !e.Encrypted || e.State != "ok" {
			t.Fatal(e)
		}
		if bytes.Contains(raw(e), []byte("FAKE_SECRET")) || bytes.Contains(raw(e), []byte("test-only")) {
			t.Fatal("private data in metrics")
		}
	}
}
func TestSSE(t *testing.T) {
	for _, s := range []string{"data: " + result + "\n\n", "data: " + strings.Replace(result, ",", ",\r\ndata: ", 1) + "\r\n\r\n"} {
		var es events
		for _, v := range []byte(s) {
			es.Write([]byte{v})
		}
		es.finish()
		if !es.success() {
			t.Fatal("split SSE")
		}
	}
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"response.failed"}

`)
	})
	invoke(b, "/responses", payload)
	if b.metrics.Totals["main"].Failed != 1 {
		t.Fatal("HTTP 200 failure ignored")
	}
}
func TestCancellationAndFirstFrame(t *testing.T) {
	lost := make(chan struct{})
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(lost)
		case <-time.After(4 * time.Second):
		}
	})
	server := httptest.NewServer(b.guard(false))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/codex/responses", strings.NewReader(payload))
	req.Host = api
	req.Header.Set("Authorization", "Bearer local-only")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadFull(res.Body, make([]byte, 10))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	res.Body.Close()
	select {
	case <-lost:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel not propagated")
	}
}
func TestDashboard(t *testing.T) {
	b := newBridge()
	b.dir = t.TempDir()
	for _, v := range []struct {
		method, path, host, origin, site string
		want                             int
	}{
		{"GET", "/", panel, "", "", 200}, {"GET", "/status", panel, "", "same-origin", 200}, {"GET", "/status", "evil.local", "", "", 403},
		{"POST", "/settings", panel, "https://evil.local", "cross-site", 403}, {"POST", "/settings", panel, "", "", 403},
		{"POST", "/settings", panel, "http://" + panel, "same-origin", 204},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(v.method, v.path, strings.NewReader(`{"Search":"bridge","Standard":"auto","Auxiliary":"native","TitleCache":true}`))
		r.Host = v.host
		r.Header.Set("Origin", v.origin)
		r.Header.Set("Sec-Fetch-Site", v.site)
		r.Header.Set("Content-Type", "application/json")
		b.guard(true).ServeHTTP(w, r)
		if w.Code != v.want || strings.Contains(w.Body.String(), "dedicated") || strings.Contains(w.Body.String(), "password") {
			t.Fatal(v, w.Code)
		}
	}
	if b.policy.Search != "bridge" || !b.policy.TitleCache {
		t.Fatal("settings")
	}
	if invoke(b, "/responses", "{}", "Authorization", "Bearer eyJinvalid").Code != 401 {
		t.Fatal("open api")
	}
}
func TestAuxiliary(t *testing.T) {
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(body, "model").String() == "gpt-6.1-luna" {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":"model_not_found"}}`)
			return
		}
		io.WriteString(w, `{"model":"gpt-6.1-terra","status":"completed"}`)
	})
	d := `{"model":"gpt-6.1-luna","input":[]}`
	if invoke(b, "/responses", d).Code != 400 {
		t.Fatal("changed primary model")
	}
	for _, k := range []string{"title", "memory"} {
		if invoke(b, "/responses", d, "X-CodexFix-Task", k).Code != 200 {
			t.Fatal(k)
		}
	}
	if invoke(b, "/responses", d).Code != 400 {
		t.Fatal("model override escaped auxiliary")
	}
}
func TestConvert(t *testing.T) {
	body := []byte(`{"model":"m","input":[{"type":"function_call","call_id":"id1"},{"type":"function_call_output","call_id":"id1","output":"raw"}],"tools":[{"type":"function","name":"f"}],"huge":9007199254740993}`)
	mid, h, e := convert(body, "lite")
	if e != nil || h != "on" {
		t.Fatal(e)
	}
	out, h, e := convert(mid, "standard")
	if e != nil || h != "off" {
		t.Fatal(e)
	}
	for _, k := range []string{"huge", "tools", "input", "model"} {
		if gjson.GetBytes(out, k).Raw != gjson.GetBytes(body, k).Raw {
			t.Fatal(k)
		}
	}
	if _, _, err := convert([]byte(`{"tools":[{"type":"web_search"}],"input":[]}`), "lite"); err == nil {
		t.Fatal("lossy conversion")
	}
}
func TestCache(t *testing.T) {
	m := newMetrics()
	r := httptest.NewRequest("POST", "/", nil)
	for i := 0; i < 3; i++ {
		e := Event{Kind: "main", State: "ok", Input: 100, Cached: 90, Measured: true}
		m.describe(&e, r, gjson.Parse(payload))
		if i > 0 {
			e.Cached = 0
		}
		e.Compact = false
		if i == 2 {
			e.tools = "different"
		}
		m.record(e, time.Now())
	}
	if !strings.Contains(m.History[1].Alert, "短间隔") || m.History[2].Alert != "工具变化" || m.Totals["main"].Cached != 90 {
		t.Fatal("cache detection")
	}
}

const query = `{"id":"thread","model":"gpt-6.2-sol","commands":{"search_query":[{"q":"example"}]},"settings":{"allowed_callers":["direct"],"external_web_access":true}}`

func TestSearch(t *testing.T) {
	var native atomic.Bool
	var attempts atomic.Int32
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/codex/alpha/search" {
			attempts.Add(1)
			if !native.Load() {
				w.WriteHeader(404)
				return
			}
			io.WriteString(w, `{"output":"native"}`)
			return
		}
		if r.Header.Get(lite) != "" || gjson.GetBytes(buf, "tools.0.type").String() != "web_search" {
			t.Error("wrong tool or Lite leak")
		}
		model := gjson.GetBytes(buf, "model").String()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.output_text.annotation.added","item_id":"a","output_index":1,"content_index":0,"annotation_index":0,"annotation":{"type":"url_citation","url":"https://example.org/guide"}}

`)
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"model":%q,"status":"completed","output":[{"type":"web_search_call","status":"completed","action":{"type":"search"}},{"id":"a","type":"message","content":[{"type":"output_text","text":%q,"annotations":[{"type":"url_citation","url":"upstream"}]}]}]}}

`, model, model)
	})
	var wg sync.WaitGroup
	for _, m := range []string{"gpt-6.2-sol", "gpt-6.3-astra", "gpt-6.1-terra"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := invoke(b, "/v1/alpha/search", strings.Replace(query, "gpt-6.2-sol", m, 1), lite, "true")
			if w.Code != 200 || !strings.Contains(w.Body.String(), m) || !strings.Contains(w.Body.String(), "https://example.org/guide") {
				t.Error(w.Body.String())
			}
		}()
	}
	wg.Wait()
	n := attempts.Load()
	native.Store(true)
	invoke(b, "/alpha/search", query)
	if attempts.Load() != n {
		t.Fatal("probe storm")
	}
	b.mu.Lock()
	b.nextProbe["search"] = time.Now().Add(-time.Hour)
	b.mu.Unlock()
	if w := invoke(b, "/alpha/search", query); w.Body.String() != `{"output":"native"}` {
		t.Fatal("recovery")
	}
	if _, err := b.answer(searchPlan{model: "sol"}, gjson.Parse(`{"model":"terra"}`), nil); err == nil {
		t.Fatal("model mismatch")
	}
	ref := b.remember("x", "https://example.org")
	if b.resolve("y", ref) != "" {
		t.Fatal("reference leak")
	}
}
func TestNoRetry(t *testing.T) {
	var n int
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) { n++; io.Copy(io.Discard, r.Body); w.WriteHeader(503) })
	for _, p := range []string{"/v1/responses", "/codex/alpha/search"} {
		if invoke(b, p, query).Code != 503 {
			t.Fatal("masked error")
		}
	}
	if n != 2 {
		t.Fatal("duplicate request")
	}
}
