package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
)

func TestPerRequestAuth(t *testing.T) {
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+r.Header.Get("Session_id") || r.Header.Get("Cookie") != "" || r.Header.Get("ChatGPT-Account-Id") != "" {
			t.Error("crossed identity boundary")
		}
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"completed","model":"astra"}`)
	})
	var wg sync.WaitGroup
	for i := 0; i < 18; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("key-test-%d", i)
			if invoke(b, "/responses", payload, "Session_id", key, "Authorization", "Bearer "+key, "Cookie", "ignore", "ChatGPT-Account-Id", "ignore").Code != 200 {
				t.Error("unexpected status")
			}
		}()
	}
	wg.Wait()
	if strings.Contains(string(raw(b.metrics.History)), "key-test-") {
		t.Fatal("key persisted")
	}
	for _, key := range []string{"", "Bearer eyJtest.something", "Bearer sess-sample", "Basic cGFzcw=="} {
		if invoke(b, "/responses", payload, "Authorization", key).Code != 401 {
			t.Fatal("accepted non API credential")
		}
	}
	if invoke(b, "/responses", payload, "X-API-Key", "other").Code != 401 {
		t.Fatal("ambiguous credentials")
	}
}
func TestTTLRejection(t *testing.T) {
	const errFrame = `data: {"type":"response.failed","response":{"error":{"code":"invalid_request_error","message":"prompt_cache_options is not supported on this model"}}}

`
	var calls atomic.Int32
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if !gjson.GetBytes(data, "prompt_cache_options").Exists() {
			io.WriteString(w, "data: "+result+"\n\n")
			return
		}
		if r.Header.Get("Session_id") == "begun" {
			io.WriteString(w, "data: {\"type\":\"response.created\"}\n\n")
		}
		io.WriteString(w, errFrame)
	})
	body := `{"stream":true,"store":false,"prompt_cache_options":{"ttl":"30m"},"model":"gpt-6.3-astra","input":[]}`
	w := invoke(b, "/responses", body)
	if calls.Load() != 2 || !strings.Contains(w.Body.String(), "response.completed") {
		t.Fatal("fallback not applied")
	}
	w = invoke(b, "/responses", body, "Session_id", "begun")
	if calls.Load() != 3 || !strings.Contains(w.Body.String(), "response.created") || !strings.Contains(w.Body.String(), "response.failed") {
		t.Fatal("unsafe replay")
	}
	b.policy.StrictTTL = true
	if invoke(b, "/responses", body).Body.String() != errFrame || calls.Load() != 4 {
		t.Fatal("strict mode changed bytes")
	}
}
func TestV1Prefix(t *testing.T) {
	var requests atomic.Int32
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		if string(body) != payload || r.Header.Get(lite) != "true" || r.URL.Path != "/codex/responses" || r.URL.RawQuery != "lang=zh" {
			t.Error("unexpected YLS request")
		}
		io.WriteString(w, `{"status":"completed"}`)
	})
	for _, p := range []string{"/v1/responses", "/codex/responses", "/responses"} {
		w := invoke(b, p+"?lang=zh", payload, lite, "true")
		if w.Code != 200 || b.metrics.History[len(b.metrics.History)-1].Path != p {
			t.Fatal(p, w.Code)
		}
	}
	if requests.Load() != 3 {
		t.Fatal("unexpected probe")
	}
}
func TestV1SearchNative(t *testing.T) {
	const native = `{ "output":"native","results":[{"future_field":1000}],"encrypted_output":"opaque" }`
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		if string(buf) != query || r.URL.Path != "/codex/alpha/search" || r.Header.Get("Authorization") != "Bearer local-only" {
			t.Error("unexpected native request")
		}
		io.WriteString(w, native)
	})
	w := invoke(b, "/v1/alpha/search", query)
	if w.Code != 200 || w.Body.String() != native || b.metrics.History[0].Path != "/v1/alpha/search" {
		t.Fatal(w.Code)
	}
}
func TestFilters(t *testing.T) {
	b := newBridge()
	for _, q := range []string{
		`{"commands":{"open":[{"ref_id":"https://evil.tld/"}]},"settings":{"filters":{"allowed_domains":["example.com"]}}}`,
		`{"commands":{"search_query":[{"q":"q","domains":["abc.com"]}]},"settings":{"filters":{"allowed_domains":["example.com"]}}}`,
		`{"commands":{"search_query":[{"q":"q"}]},"settings":{"filters":{"allowed_domains":[]}}}`,
		`{"commands":{"search_query":[{"q":"q"}]},"settings":{"external_web_access":"indexed"}}`,
	} {
		if _, err := b.plan(gjson.Parse(q), "id"); err == nil {
			t.Fatal("weakened settings")
		}
	}
	if allowed("https://badexample.com/", []string{"example.com"}) || !allowed("https://sub.example.com/", []string{"example.com"}) {
		t.Fatal("invalid domain filtering")
	}
}
func TestMediaIsolation(t *testing.T) {
	b := newBridge()
	r := httptest.NewRequest("POST", "/local/media", nil)
	r.Header.Set("Authorization", "Bearer unwanted")
	r.Header.Set("X-CodexFix-Reader", randomID()[:32])
	w := httptest.NewRecorder()
	b.media.poll(w, r)
	if w.Code != 400 {
		t.Fatal("reader accepted credential")
	}
}
