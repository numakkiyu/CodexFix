package main

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/tidwall/gjson"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGatewayBoundary(t *testing.T) {
	count := 0
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		count++
		if r.Header.Get("Authorization") != "Bearer local-only" || r.Header.Get("X-Codex-Future") != "yes" || r.Header.Get("X-OpenAI-Internal-Codex-Next") != "yes" {
			t.Error("protocol header lost")
		}
		for _, k := range []string{"ChatGPT-Account-ID", "X-Login", "Cookie", "X-Codex-Token", "X-OpenAI-Internal-Codex-Residency", "X-Codex-Skip", "X-CodexFix-Task"} {
			if r.Header.Get(k) != "" {
				t.Error("unexpected header", k)
			}
		}
		body, _ := io.ReadAll(r.Body)
		if r.URL.RequestURI() != "/codex/responses/resp_123?include=foo" || string(body) != "opaque" {
			t.Error("changed request")
		}
		w.Header().Set("X-Codex-Next", "keep")
		w.Header().Set("X-Codex-Authorization", "never")
		w.Header().Set("Set-Cookie", "never")
		w.WriteHeader(206)
		w.Write([]byte{0, 1, 2, 3})
	})
	w := invoke(b, "/v1/responses/resp_123?include=foo", "opaque", "ChatGPT-Account-ID", "private", "Cookie", "private", "X-Login", "private", "X-Codex-Token", "private", "X-OpenAI-Internal-Codex-Residency", "private", "X-Codex-Skip", "private", "Connection", "X-Codex-Skip", "X-Codex-Future", "yes", "X-OpenAI-Internal-Codex-Next", "yes", "X-CodexFix-Task", "memory")
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), []byte{0, 1, 2, 3}) || w.Header().Get("X-Codex-Next") != "keep" || w.Header().Get("Set-Cookie") != "" || w.Header().Get("X-Codex-Authorization") != "" || b.metrics.History[0].Path != "/v1/*" {
		t.Fatal("opaque route")
	}
	for _, path := range []string{"/v1/../other", "/v1/a%2Fb", "/v1//else", "/other", "/v1/https://other", "/v1/a%3Fb"} {
		if invoke(b, path, "").Code < 400 {
			t.Error(path)
		}
	}
	for _, key := range []string{"sk-proj-test", "sk-svcacct-test", "eyJ-test", "sess-test"} {
		if invoke(b, "/v1/files", "", "Authorization", "Bearer "+key).Code != 401 {
			t.Error("login credential accepted")
		}
	}
	if invoke(b, "/v1/files", "", "X-OpenAI-Actor-Authorization", "other").Code != 401 || count != 1 {
		t.Fatal("dual delivery")
	}
}
func TestNativeSearchBeforeParsing(t *testing.T) {
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		d, _ := io.ReadAll(r.Body)
		if string(d) != "future wire" {
			t.Error("changed wire")
		}
		w.Header().Set("X-Codex-Future", "ok")
		io.WriteString(w, "future reply")
	})
	w := invoke(b, "/v1/alpha/search", "future wire")
	if w.Code != 200 || w.Body.String() != "future reply" || w.Header().Get("X-Codex-Future") != "ok" {
		t.Fatal("native")
	}
}
func TestNativeAuxMarkers(t *testing.T) {
	var models, keys []string
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		models = append(models, model)
		keys = append(keys, gjson.GetBytes(body, "prompt_cache_key").String())
		if model == "gpt-6.1-luna" {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":"model_not_found"}}`)
			return
		}
		io.WriteString(w, `{"status":"completed"}`)
	})
	b.policy.TitleCache = true
	title := `{"model":"gpt-6.1-luna","client_metadata":{"x-codex-turn-metadata":"{\"thread_source\":\"thread_title\"}"},"input":[]}`
	for i := 0; i < 2; i++ {
		if invoke(b, "/v1/responses", title).Code != 200 {
			t.Fatal("title")
		}
	}
	if invoke(b, "/v1/responses", `{"model":"gpt-6.1-luna","input":[]}`, "X-OpenAI-Memgen-Request", "true").Code != 200 {
		t.Fatal("memory")
	}
	if invoke(b, "/v1/responses", `{"model":"gpt-6.1-luna","input":[],"tools":[{"type":"function"}]}`, "X-OpenAI-Memgen-Request", "true").Code != 400 {
		t.Fatal("tool task changed")
	}
	invoke(b, "/v1/responses", `{"model":"gpt-6.3-astra","text":{"format":{"schema":{"properties":{"title":{}}}}}}`)
	invoke(b, "/v1/responses", `{"model":"gpt-6-luna","prompt_cache_key":"existing"}`, "X-Codex-Turn-Metadata", `{"thread_source":"thread_title"}`)
	if strings.Join(models, ",") != "gpt-6.1-luna,gpt-6.1-terra,gpt-6.1-terra,gpt-6.1-terra,gpt-6.1-luna,gpt-6.3-astra,gpt-6-luna" || keys[0] == "" || keys[0] != keys[2] || keys[3] != "" || keys[5] != "" || keys[6] != "existing" {
		t.Fatal("wrong routing or key")
	}
}
func TestLongHistoryPrefix(t *testing.T) {
	m := newMetrics()
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("Session_id", "session")
	for i, tail := range []string{"1", "1,2", "3,2"} {
		e := Event{State: "ok", Kind: "main", Input: 500, Measured: true}
		m.describe(&e, r, gjson.Parse(`{"input":[`+strings.Repeat("0,", 300)+tail+"]}"))
		m.record(e, time.Now())
		if i == 1 && !strings.Contains(m.History[i].Alert, "未变") || i == 2 && m.History[i].Alert != "历史前缀变化" {
			t.Fatal("prefix", i)
		}
	}
}
func TestSearchGroupsAndHints(t *testing.T) {
	var domainsSeen []string
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		d, _ := io.ReadAll(r.Body)
		domain := gjson.GetBytes(d, "tools.0.filters.allowed_domains.0").String()
		domainsSeen = append(domainsSeen, domain)
		if domain == "a.com" && !bytes.Contains(d, []byte("last 7 days")) {
			t.Error("recency lost")
		}
		if gjson.GetBytes(d, "model").String() != "astra" || r.Header.Get(lite) != "" {
			t.Error("wrong search model")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"model":"astra","status":"completed","usage":{"input_tokens":80,"input_tokens_details":{"cached_tokens":40}},"output":[{"type":"web_search_call","status":"completed","action":{"type":"search"}},{"type":"message","content":[{"type":"output_text","text":"ok","annotations":[{"type":"url_citation","url":"https://%s/"}]}]}]}}

`, domain)
	})
	b.policy.Search = "bridge"
	q := `{"model":"astra","commands":{"search_query":[{"q":"A","recency":7,"domains":["a.com"]},{"q":"B","domains":["b.com"]}]}}`
	w := invoke(b, "/v1/alpha/search", q, lite, "true")
	if w.Code != 200 || strings.Join(domainsSeen, ",") != "a.com,b.com" || !strings.Contains(w.Body.String(), "unverified") || !strings.Contains(w.Body.String(), "https://b.com/") || b.metrics.History[0].Input != 160 || b.metrics.History[0].Cached != 80 {
		t.Fatal("split search", w.Body)
	}
	p, err := b.plan(gjson.Parse(`{"commands":{"open":[{"ref_id":"https://example.com/doc","lineno":38}]}}`), "id")
	if err != nil || !strings.Contains(string(p.body), "line 38") {
		t.Fatal("line hint")
	}
	if !samePage("https://EXAMPLE.com:443/doc/#top", "https://example.com/doc", nil) || samePage("https://a.com/x", "https://a.com/y", nil) || samePage("https://a.com/x?x=1", "https://a.com/x", nil) {
		t.Fatal("page identity")
	}
	if invoke(b, "/v1/alpha/search", strings.Replace(q, "7,", "-1,", 1)).Code != 422 || len(domainsSeen) != 2 {
		t.Fatal("invalid operation dispatched")
	}
}
func TestServiceDiagnostics(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	if err := os.WriteFile(path, make([]byte, 65536), 0600); err != nil {
		t.Fatal(err)
	}
	serviceFailure(dir, errors.New("do not record me"))
	serviceFailure(dir, errHealth)
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte("do not")) || !bytes.Contains(data, []byte("health_check_failed")) {
		t.Fatal("service log")
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatal(err)
	}
}
func TestSearchPartialAndStreamingCalls(t *testing.T) {
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.output_item.done","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"open_page","url":"https://developers.openai.com/api/docs/guides/pdf-files","sources":[{"url":"https://developers.openai.com/api/docs/guides/images-vision"}]}}}

`)
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"model":"gpt-6.2-sol","status":"completed","usage":{"input_tokens":300,"output_tokens":50,"input_tokens_details":{"cached_tokens":100}},"output":[{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"open_page","url":"https://upstream/masked"}},{"id":"m_1","type":"message","content":[{"type":"output_text","text":"PDF and vision docs retrieved","annotations":[{"type":"url_citation","url":"https://upstream/masked"}]}]}]}}

`)
	})
	b.policy.Search = "bridge"
	q := `{"model":"gpt-6.2-sol","commands":{"open":[{"ref_id":"https://developers.openai.com/api/docs/guides/pdf-files"},{"ref_id":"https://developers.openai.com/api/docs/guides/tools-web-search"}],"search_query":[{"q":"OpenAI PDF guide"}]}}`
	w := invoke(b, "/v1/alpha/search", q)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "PDF and vision docs retrieved") || !strings.Contains(w.Body.String(), "https://developers.openai.com/api/docs/guides/pdf-files") || !strings.Contains(w.Body.String(), "https://developers.openai.com/api/docs/guides/images-vision") || !strings.Contains(w.Body.String(), "partial") && !strings.Contains(w.Body.String(), "redirected") {
		t.Fatal("partial search failed", w.Code, w.Body.String())
	}
}
func TestSearchRejectsUnsearchedAndPassesUpstreamErrors(t *testing.T) {
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("UPSTREAM_429")) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "9")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"model":"gpt-6.2-sol","status":"completed","output":[{"id":"m_1","type":"message","content":[{"type":"output_text","text":"guessed without search","annotations":[{"type":"url_citation","url":"https://example.org/"}]}]}]}}

`)
	})
	b.policy.Search = "bridge"
	if w := invoke(b, "/v1/alpha/search", `{"model":"gpt-6.2-sol","commands":{"search_query":[{"q":"no search"}]}}`); w.Code != 502 {
		t.Fatal("accepted unsearched answer", w.Code, w.Body.String())
	}
	w := invoke(b, "/v1/alpha/search", `{"model":"gpt-6.2-sol","commands":{"search_query":[{"q":"UPSTREAM_429"}]}}`)
	if w.Code != 429 || w.Header().Get("Retry-After") != "9" || !strings.Contains(w.Body.String(), "rate_limit_error") {
		t.Fatal("upstream error not passed through", w.Code, w.Body.String())
	}
}
func TestOversizedResponseNotCountedAsFailure(t *testing.T) {
	huge := strings.Repeat("A", maxCapture+1024)
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"%s\"}\n\n", huge)
	})
	w := invoke(b, "/v1/responses", `{"model":"gpt-6.3-astra","input":[]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), huge) {
		t.Fatal("oversized stream truncated")
	}
	e := b.metrics.History[len(b.metrics.History)-1]
	if e.State != "ok" || b.metrics.Totals["main"].Failed != 0 || e.Alert == "" {
		t.Fatal("oversized response marked failed", e, b.metrics.Totals["main"])
	}
}
