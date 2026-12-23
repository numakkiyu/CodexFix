package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxCapture = 12 << 20

type capture struct {
	sync.Mutex
	data []byte
	full bool
}

func (c *capture) Write(p []byte) (int, error) {
	c.Lock()
	defer c.Unlock()
	if !c.full {
		if len(c.data)+len(p) > maxCapture {
			c.full = true
			c.data = nil
		} else {
			c.data = append(c.data, p...)
		}
	}
	return len(p), nil
}
func (c *capture) bytes() []byte { c.Lock(); defer c.Unlock(); return c.data }
func unpack(data []byte, encoding string) []byte {
	switch encoding {
	case "", "identity":
		return data
	case "zstd":
		d, err := zstd.NewReader(bytes.NewReader(data), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(32<<20))
		if err != nil {
			return nil
		}
		defer d.Close()
		buf, err := io.ReadAll(io.LimitReader(d, maxCapture+1))
		if err == nil && len(buf) <= maxCapture {
			return buf
		}
	}
	return nil
}
func fail(w http.ResponseWriter, e *Event, code int, msg string) {
	e.Code = code
	e.State = msg
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"type": "codexfix", "message": msg}})
}
func (b *Bridge) upstream(r *http.Request, path string, body io.Reader, length int64, encoded bool, light string) (*http.Response, error) {
	u, err := http.NewRequestWithContext(r.Context(), r.Method, b.origin+path, body)
	if err != nil {
		return nil, err
	}
	u.URL.RawQuery = r.URL.RawQuery
	u.ContentLength = length
	u.GetBody = nil
	protocolHeaders(u.Header, r.Header, false)
	if encoded && r.Header.Get("Content-Encoding") != "" {
		u.Header.Set("Content-Encoding", r.Header.Get("Content-Encoding"))
	}
	if light == "off" {
		u.Header.Del(lite)
	} else if light == "on" {
		u.Header.Set(lite, "true")
	}
	for _, key := range []string{"Authorization", "X-Api-Key"} {
		if val := r.Header.Get(key); val != "" {
			u.Header.Set(key, val)
		}
	}
	return b.client.Do(u)
}

func scope(r *http.Request) string { return r.Header.Get("Authorization") + r.Header.Get("X-Api-Key") }
func (b *Bridge) proxy(w http.ResponseWriter, r *http.Request) {
	path := route(r.URL.Path)
	if path == "" {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Upgrade") != "" {
		http.Error(w, "HTTP Responses only", 405)
		return
	}
	switch path {
	case "/codex/responses", "/codex/responses/compact", "/codex/alpha/search":
		if r.Method != "POST" {
			http.Error(w, "POST required", 405)
			return
		}
	case "/codex/models":
		if r.Method != "GET" {
			http.Error(w, "GET required", 405)
			return
		}
	default:
		switch r.Method {
		case "GET", "POST", "HEAD", "PUT", "PATCH", "DELETE":
		default:
			http.Error(w, "unsupported method", 405)
			return
		}
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	r = r.WithContext(ctx)
	b.mu.Lock()
	policy := b.policy
	b.mu.Unlock()
	e := Event{Kind: "main", Path: strings.Clone(r.URL.Path), Route: "native", State: "interrupted"}
	begin := time.Now()
	defer func() { b.metrics.record(e, begin) }()
	switch path {
	case "/codex/alpha/search":
		b.search(w, r, &e, policy.Search)
		return
	case "/codex/models":
		e.Kind = "models"
	case "/codex/responses/compact":
		e.Kind = "compact"
	case "/codex/responses":
	default:
		b.passthrough(w, r, path, &e, cancel)
		return
	}
	var body io.Reader
	length := r.ContentLength
	enc := r.Header.Get("Content-Encoding")
	var cap capture
	var raw []byte
	light := ""
	conv := r.Header.Get("X-Codexfix-Convert")
	explicit := r.Header.Get("X-Codexfix-Task")
	var source io.Reader = r.Body
	// Ordinary main requests remain streaming. Only peek for local media,
	// explicitly requested transformations or active auxiliary rules.
	media := b.media.active() && conv == "" && explicit == ""
	hinted := auxiliary(r, gjson.Result{}) != ""
	forced := conv != "" || explicit == "title" || explicit == "memory"
	peek := length >= 0 && length <= 512<<10 && (policy.TitleCache || b.mode("luna", policy.Auxiliary))
	if path == "/codex/responses" && (media || forced || hinted || peek) {
		head, err := io.ReadAll(io.LimitReader(r.Body, maxCapture+1))
		if err != nil {
			fail(w, &e, 400, "request read failed")
			return
		}
		source = io.MultiReader(bytes.NewReader(head), r.Body)
		var decoded []byte
		if len(head) <= maxCapture {
			decoded = unpack(head, enc)
		}
		if !gjson.ValidBytes(decoded) {
			if forced {
				fail(w, &e, 400, "invalid or oversized adaptation")
				return
			}
		} else {
			if media && bytes.Contains(decoded, []byte("[[cfvideo:")) && b.mediaRequest(w, r, &e, decoded) {
				return
			}
			x := gjson.ParseBytes(decoded)
			kind := auxiliary(r, x)
			if kind != "" {
				e.Kind = kind
			}
			if conv != "" {
				raw, light, err = convert(decoded, conv)
				if err != nil {
					fail(w, &e, 422, err.Error())
					return
				}
				e.Route = conv
			}
			if kind == "title" && policy.TitleCache && !x.Get("prompt_cache_key").Exists() {
				if raw == nil {
					raw = decoded
				}
				raw, _ = sjson.SetBytes(raw, "prompt_cache_key", b.metrics.hash(scope(r), "title-v1", x.Get("model").String(), x.Get("instructions").Raw, x.Get("text.format").Raw))
			}
			if kind != "" && x.Get("model").String() == "gpt-6.1-luna" && b.mode("luna", policy.Auxiliary) {
				if raw == nil {
					raw = decoded
				}
				raw, _ = sjson.SetBytes(raw, "model", "gpt-6.1-terra")
				e.Route = "aux-terra"
			}
		}
	}
	if raw != nil {
		body = bytes.NewReader(raw)
		length = int64(len(raw))
		enc = ""
	} else if length != 0 {
		body = io.TeeReader(source, &cap)
	}
	res, err := b.upstream(r, path, body, length, raw == nil, light)
	if err != nil {
		fail(w, &e, 502, "upstream unavailable")
		return
	}
	wire := cap.bytes()
	if raw != nil {
		wire = raw
	} else {
		raw = unpack(wire, enc)
	}
	x := gjson.ParseBytes(raw)
	b.metrics.describe(&e, r, x)
	replay := length > 0 && int64(len(wire)) == length || length < 0 && gjson.ValidBytes(wire)
	if path == "/codex/responses" && replay && !policy.StrictTTL && x.Get("prompt_cache_options.ttl").String() == "30m" && only(x.Get("prompt_cache_options"), "ttl") && x.Get("stream").Bool() && !x.Get("store").Bool() && !e.Compact && !e.Encrypted && !bytes.Contains(raw, []byte("prompt_cache_breakpoint")) && rejectedTTL(res) {
		d, delErr := sjson.DeleteBytes(raw, "prompt_cache_options")
		if delErr == nil {
			res.Body.Close()
			e.Route = "default-ttl"
			w.Header().Set("X-CodexFix-Cache", "unsupported-30m-used-default")
			res, err = b.upstream(r, "/codex/responses", bytes.NewReader(d), int64(len(d)), false, light)
			if err != nil {
				fail(w, &e, 502, "default-cache upstream unavailable")
				return
			}
		}
	}
	if path == "/codex/responses" && replay && auxiliary(r, x) != "" && e.Model == "gpt-6.1-luna" && policy.Auxiliary != "native" && len(x.Get("tools").Array()) == 0 && !x.Get(`input.#(type=="additional_tools")`).Exists() {
		if res.StatusCode == 400 {
			prefix, er := io.ReadAll(io.LimitReader(res.Body, 65536))
			if er == nil && (gjson.GetBytes(prefix, "error.code").String() == "model_not_found" || bytes.Contains(prefix, []byte("不支持的模型或者已下架"))) {
				res.Body.Close()
				b.observe("luna", true)
				e.Route = "aux-terra"
				data, _ := sjson.SetBytes(raw, "model", "gpt-6.1-terra")
				res, err = b.upstream(r, "/codex/responses", bytes.NewReader(data), int64(len(data)), false, light)
				if err != nil {
					fail(w, &e, 502, "auxiliary upstream unavailable")
					return
				}
			} else {
				res.Body = &prefixed{io.MultiReader(bytes.NewReader(prefix), res.Body), res.Body}
			}
		} else if res.StatusCode == 200 {
			b.observe("luna", false)
		}
	}
	defer res.Body.Close()
	b.relay(w, res, &e, cancel)
}

type prefixed struct {
	io.Reader
	io.Closer
}
type writer struct {
	w     http.ResponseWriter
	timer *time.Timer
	tap   io.Writer
}

func (s writer) Write(p []byte) (int, error) {
	s.timer.Reset(15 * time.Minute)
	ctl := http.NewResponseController(s.w)
	_ = ctl.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	n, err := s.w.Write(p)
	if err == nil {
		_ = ctl.Flush()
		_, _ = s.tap.Write(p[:n])
	}
	return n, err
}
func (b *Bridge) relay(w http.ResponseWriter, res *http.Response, e *Event, cancel context.CancelFunc) {
	e.Code = res.StatusCode
	protocolHeaders(w.Header(), res.Header, true)
	w.WriteHeader(e.Code)
	timer := time.AfterFunc(15*time.Minute, cancel)
	defer timer.Stop()
	var buf capture
	var tap io.Writer = &buf
	sse := strings.Contains(res.Header.Get("Content-Type"), "text/event-stream")
	var stream events
	if sse {
		tap = &stream
	}
	_, err := io.Copy(writer{w, timer, tap}, res.Body)
	if err != nil {
		e.State = "stream interrupted"
		panic(http.ErrAbortHandler)
	}
	if e.Code < 200 || e.Code >= 300 {
		e.State = "HTTP error"
		return
	}
	if sse {
		stream.finish()
		if stream.bad && !stream.failed {
			e.Alert = "大响应体跳过统计"
		} else if !stream.success() {
			e.State = "SSE failed or incomplete"
			return
		} else {
			b.metrics.usage(e, stream.final)
		}
	} else if buf.full {
		e.Alert = "大响应体跳过统计"
	} else {
		x := gjson.ParseBytes(buf.bytes())
		if x.Get("error").IsObject() || x.Get("status").String() == "failed" || x.Get("status").String() == "incomplete" {
			e.State = "response failed"
			return
		}
		if !x.Exists() {
			e.State = "unverified response"
			return
		}
		b.metrics.usage(e, x)
	}
	e.State = "ok"
}

// A side observer only. The relay writes and flushes each original byte slice first.
type events struct {
	line, data        []byte
	bad, failed, done bool
	final             gjson.Result
	on                func(gjson.Result)
}

func (s *events) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && !s.bad {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			i = len(p)
		}
		if len(s.line)+len(s.data)+i > maxCapture {
			s.bad = true
			break
		}
		s.line = append(s.line, p[:i]...)
		if i == len(p) {
			break
		}
		p = p[i+1:]
		s.consume()
	}
	return n, nil
}
func (s *events) consume() {
	line := bytes.TrimSuffix(s.line, []byte("\r"))
	s.line = s.line[:0]
	if len(line) == 0 {
		if len(s.data) == 0 {
			return
		}
		if string(bytes.TrimSpace(s.data)) != "[DONE]" {
			x := gjson.ParseBytes(s.data)
			switch x.Get("type").String() {
			case "response.completed", "response.done":
				s.final = x.Get("response")
				s.done = true
			case "response.failed", "response.incomplete", "error":
				s.failed = true
			}
			if s.on != nil {
				s.on(x)
			}
		}
		s.data = s.data[:0]
	} else if bytes.HasPrefix(line, []byte("data:")) {
		if len(s.data) > 0 {
			s.data = append(s.data, '\n')
		}
		s.data = append(s.data, bytes.TrimPrefix(line[5:], []byte(" "))...)
	}
}
func (s *events) finish() {
	if len(s.line) > 0 {
		s.consume()
	}
	s.consume()
}
func (s *events) success() bool {
	return s.done && !s.bad && !s.failed && s.final.IsObject() && s.final.Get("status").String() == "completed"
}

var unsupported = errors.New("unsupported conversion: only one plain function group is reversible")
