package main

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Only simple API segments are joined to the fixed upstream. Never accept
// absolute URLs, escaped separators, dot segments or alternate origins.
var apiPath = regexp.MustCompile("^/(v1|codex)/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)*/?$")

func route(path string) string {
	switch path {
	case "/responses", "/alpha/search", "/responses/compact", "/models":
		return "/codex" + path
	}
	if !apiPath.MatchString(path) {
		return ""
	}
	return "/codex/" + strings.SplitN(path, "/", 3)[2]
}

// Accept new protocol fields within Codex namespaces. Never propagate
// arbitrary login, account, proxy, cookie or connection-specific headers.
func protocolHeaders(dst, src http.Header, response bool) {
	skip := map[string]bool{}
	for _, v := range src.Values("Connection") {
		for _, k := range strings.Split(v, ",") {
			skip[strings.ToLower(strings.TrimSpace(k))] = true
		}
	}
	for k, vs := range src {
		name := strings.ToLower(k)
		if skip[name] {
			continue
		}
		ok := false
		switch name {
		case "content-type", "openai-beta", "openai-version", "x-request-id":
			ok = true
		case "content-encoding", "content-language", "content-disposition", "content-range", "accept-ranges", "etag", "last-modified", "retry-after", "openai-processing-ms", "x-reasoning-included":
			ok = response
		case "accept", "user-agent", "originator", "version", "session_id", "conversation_id", "x-client-request-id", "x-openai-memgen-request", "x-openai-subagent", "range", "if-none-match", "if-modified-since", "if-match", "prefer":
			ok = !response
		default:
			ok = strings.HasPrefix(name, "x-codex-") || strings.HasPrefix(name, "x-responsesapi-") ||
				strings.HasPrefix(name, "x-openai-internal-codex-") || (response && strings.HasPrefix(name, "x-ratelimit-"))
			for _, part := range []string{"auth", "cookie", "token", "secret", "credential", "account", "api-key", "api_key", "residency", "attestation", "assertion", "identity", "signature"} {
				if strings.Contains(name, part) {
					ok = false
					break
				}
			}
			if response && strings.HasPrefix(name, "x-ratelimit-") {
				ok = true
			}
		}
		if ok {
			dst[http.CanonicalHeaderKey(k)] = vs
		}
	}
}

// Generic routes carry opaque content. Never retain resource IDs, request or
// response bytes in diagnostics, and never apply Responses-specific retries.
func (b *Bridge) passthrough(w http.ResponseWriter, r *http.Request, path string, e *Event, cancel context.CancelFunc) {
	e.Kind = "other"
	e.Path = "/v1/*"
	if strings.HasPrefix(r.URL.Path, "/codex/") {
		e.Path = "/codex/*"
	}
	res, err := b.upstream(r, path, r.Body, r.ContentLength, true, "")
	if err != nil {
		fail(w, e, 502, "upstream unavailable")
		return
	}
	defer res.Body.Close()
	b.opaque(w, res, e, cancel)
}

func (b *Bridge) opaque(w http.ResponseWriter, res *http.Response, e *Event, cancel context.CancelFunc) {
	e.Code = res.StatusCode
	protocolHeaders(w.Header(), res.Header, true)
	w.WriteHeader(e.Code)
	timer := time.AfterFunc(15*time.Minute, cancel)
	defer timer.Stop()
	if _, err := io.Copy(writer{w, timer, io.Discard}, res.Body); err != nil {
		e.State = "stream interrupted"
		panic(http.ErrAbortHandler)
	}
	e.State = "ok"
	if e.Code >= 400 {
		e.State = "HTTP error"
	}
}

func auxiliary(r *http.Request, x gjson.Result) string {
	if x.Get("tools.#").Int() > 0 || x.Get(`input.#(type=="additional_tools")`).Exists() {
		return ""
	}
	switch r.Header.Get("X-CodexFix-Task") {
	case "title", "memory":
		return r.Header.Get("X-CodexFix-Task")
	}
	if r.Header.Get("X-OpenAI-Memgen-Request") == "true" {
		return "memory"
	}
	for _, meta := range []string{r.Header.Get("X-Codex-Turn-Metadata"), x.Get("client_metadata.x-codex-turn-metadata").String()} {
		if gjson.Get(meta, "thread_source").String() == "thread_title" {
			return "title"
		}
	}
	// A title-shaped user schema alone must not redirect a main model.
	switch x.Get("model").String() {
	case "gpt-6.1-luna", "gpt-6-luna", "gpt-5.6-luna":
		if kind := task(x); kind != "main" {
			return kind
		}
	}
	return ""
}
