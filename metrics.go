package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

type Event struct {
	Time, Kind, Route, Model, Reported, State, Alert, Path string
	Code                                                   int
	Input, Cached, Output, Millis, Gap                     int64
	Measured, Compact, Encrypted, KeyChanged               bool
	session, tools, fixed, key                             string
	count                                                  int
	digest, baseline, prefix                               string
}
type Total struct{ Requests, Failed, Measured, Input, Cached, Output, Zero, Drops int64 }
type Metrics struct {
	sync.Mutex
	secret  []byte
	Last    map[string]Event
	History []Event
	Totals  map[string]Total
}

func newMetrics() *Metrics {
	return &Metrics{secret: []byte(randomID()), Last: map[string]Event{}, Totals: map[string]Total{}}
}
func (m *Metrics) hash(s ...string) string {
	h := hmac.New(sha256.New, m.secret)
	for _, v := range s {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

var safeName = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

func modelName(s string) string {
	if safeName.MatchString(s) && !strings.HasPrefix(s, "sk-") {
		return strings.Clone(s)
	}
	return "?"
}
func task(x gjson.Result) string {
	p := x.Get("text.format.schema.properties")
	if p.Get("title").Exists() && len(p.Map()) == 1 {
		return "title"
	}
	if p.Get("raw_memory").Exists() || p.Get("rollout_summary").Exists() || p.Get("memory").Exists() && p.Get("discard").Exists() || p.Get("preference").Exists() && p.Get("superseded").Exists() {
		return "memory"
	}
	return "main"
}
func (m *Metrics) describe(e *Event, r *http.Request, x gjson.Result) {
	e.Model = modelName(x.Get("model").String())
	if e.Kind == "main" {
		if kind := auxiliary(r, x); kind != "" {
			e.Kind = kind
		}
	}
	k := x.Get("prompt_cache_key").String()
	sid := r.Header.Get("Session_id")
	if sid == "" {
		sid = r.Header.Get("X-Codex-Session-Id")
	}
	if sid == "" {
		sid = k
	}
	if e.Kind == "search" {
		sid = x.Get("id").String()
	}
	if sid != "" {
		e.session = m.hash(scope(r), e.Kind, e.Model, sid)
	}
	e.key = m.hash(k)
	e.fixed = m.hash(x.Get("instructions").Raw, x.Get("reasoning").Raw)
	e.tools = m.hash(x.Get("tools").Raw)
	m.Lock()
	prev := m.Last[e.session]
	m.Unlock()
	e.baseline = prev.digest
	h := hmac.New(sha256.New, m.secret)
	sum := func() string { return hex.EncodeToString(h.Sum(nil)[:12]) }
	if prev.count == 0 {
		e.prefix = sum()
	}
	x.Get("input").ForEach(func(_, item gjson.Result) bool {
		switch item.Get("type").String() {
		case "additional_tools":
			e.tools = m.hash(e.tools, item.Get("tools").Raw)
		case "compaction_trigger":
			e.Compact = true
		case "compaction", "reasoning":
			if item.Get("encrypted_content").Exists() {
				e.Encrypted = true
			}
		}
		h.Write([]byte(item.Raw))
		h.Write([]byte{0})
		e.count++
		if e.count == prev.count {
			e.prefix = sum()
		}
		return true
	})
	e.digest = sum()
}
func (m *Metrics) usage(e *Event, x gjson.Result) {
	e.Reported = modelName(x.Get("model").String())
	if k := x.Get("prompt_cache_key").String(); k != "" && e.key != "" && e.key != m.hash("") {
		e.KeyChanged = e.key != m.hash(k)
	}
	e.Input = x.Get("usage.input_tokens").Int()
	e.Output = x.Get("usage.output_tokens").Int()
	c := x.Get("usage.input_tokens_details.cached_tokens")
	e.Cached = c.Int()
	e.Measured = c.Type == gjson.Number && e.Input > 0 && e.Cached >= 0 && e.Cached <= e.Input
}
func (m *Metrics) record(e Event, begin time.Time) {
	m.Lock()
	defer m.Unlock()
	now := time.Now()
	e.Time = now.Format(time.RFC3339)
	e.Millis = now.Sub(begin).Milliseconds()
	t := m.Totals[e.Kind]
	t.Requests++
	if e.State != "ok" {
		t.Failed++
		if e.Encrypted {
			e.Alert = "加密历史请求失败，保留原项"
		}
	}
	if e.Measured {
		t.Measured++
		t.Input += e.Input
		t.Cached += e.Cached
		t.Output += e.Output
		if e.Cached == 0 {
			t.Zero++
		}
		if prev, ok := m.Last[e.session]; ok && e.session != "" {
			at, _ := time.Parse(time.RFC3339, prev.Time)
			e.Gap = int64(now.Sub(at).Seconds())
			if e.Cached == 0 || float64(prev.Cached)/float64(prev.Input)-float64(e.Cached)/float64(e.Input) > 0.2 {
				t.Drops++
				switch {
				case e.Compact || prev.Compact:
					e.Alert = "压缩边界"
				case prev.key != e.key:
					e.Alert = "缓存键变化"
				case prev.tools != e.tools:
					e.Alert = "工具变化"
				case prev.fixed != e.fixed:
					e.Alert = "指令或推理设置变化"
				case e.baseline != prev.digest:
					e.Alert = "并发请求，前缀不可比较"
				case prev.count > e.count || e.prefix != prev.digest:
					e.Alert = "历史前缀变化"
				case e.Gap < 60:
					e.Alert = "短间隔下降，输入前缀未变"
				default:
					e.Alert = "长间隔下降，原因未知"
				}
			}
		}
		if e.session != "" && e.State == "ok" {
			if len(m.Last) >= 256 {
				for k := range m.Last {
					delete(m.Last, k)
					break
				}
			}
			m.Last[e.session] = e
		}
	}
	m.Totals[e.Kind] = t

	m.History = append(m.History, e)
	if len(m.History) > 100 {
		m.History = m.History[1:]
	}
}
