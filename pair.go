package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// An ordinary-user decoder holds a long poll. Neither the file path nor any
// Authorization header crosses this channel. The desktop supplies all API auth.
type mediaJob struct {
	request []byte
	reply   chan []byte
	ctx     context.Context
}
type mediaSession struct {
	jobs    chan mediaJob
	results chan []byte
	done    chan struct{}
	busy    chan struct{}
	owner   string
	pairs   map[string][]json.RawMessage
	size    int
}
type mediaHub struct {
	sync.Mutex
	sessions map[string]*mediaSession
}

func newHub() *mediaHub          { return &mediaHub{sessions: map[string]*mediaSession{}} }
func (h *mediaHub) active() bool { h.Lock(); defer h.Unlock(); return len(h.sessions) > 0 }

var pairID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var marker = regexp.MustCompile(`^\[\[cfvideo:([0-9a-f]{32})\]\]`)

func (h *mediaHub) poll(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("X-CodexFix-Reader")
	if r.Method != "POST" || !pairID.MatchString(id) || scope(r) != "" {
		http.Error(w, "invalid reader", 400)
		return
	}
	h.Lock()
	s := h.sessions[id]
	if r.Header.Get("X-CodexFix-Result") != "" {
		h.Unlock()
		if s == nil {
			http.Error(w, "reader expired", 410)
			return
		}
		buf, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 25<<20))
		if err != nil || !gjson.ValidBytes(buf) {
			http.Error(w, "decoder result", 400)
			return
		}
		select {
		case s.results <- buf:
			w.WriteHeader(204)
		case <-s.done:
			http.Error(w, "expired", 410)
		case <-time.After(3 * time.Second):
			http.Error(w, "no pending call", 409)
		}
		return
	}
	if s != nil || len(h.sessions) >= 4 {
		h.Unlock()
		http.Error(w, "reader conflict", 409)
		return
	}
	s = &mediaSession{jobs: make(chan mediaJob), results: make(chan []byte), done: make(chan struct{}), busy: make(chan struct{}, 1), pairs: make(map[string][]json.RawMessage)}
	h.sessions[id] = s
	h.Unlock()
	defer func() { h.Lock(); delete(h.sessions, id); close(s.done); h.Unlock() }()
	w.Header().Set("Content-Type", "application/x-ndjson")
	fmt.Fprintln(w, `{"ready":true}`)
	w.(http.Flusher).Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case j := <-s.jobs:
			if _, err := w.Write(append(j.request, '\n')); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-j.ctx.Done():
				return
			case <-r.Context().Done():
				return
			case <-time.After(35 * time.Second):
				return
			case answer := <-s.results:
				select {
				case j.reply <- answer:
				case <-j.ctx.Done():
					return
				case <-r.Context().Done():
					return
				}
			}
		}
	}
}
func (f *movie) attach(ctx context.Context) error {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(result []byte) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", "http://"+api+"/local/media", bytes.NewReader(result))
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-CodexFix-Reader", f.id)
		if result != nil {
			req.Header.Set("X-CodexFix-Result", "1")
		}
		return client.Do(req)
	}
	res, err := send(nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("video reader unavailable")
	}
	d := json.NewDecoder(res.Body)
	var hello struct{ Ready bool }
	if d.Decode(&hello) != nil || !hello.Ready {
		return errors.New("reader not ready")
	}
	fmt.Printf("[[cfvideo:%s]]\n", f.id)
	fmt.Println("Prefix your first Codex question with the marker above. Leave this window open. Ctrl+C detaches.")
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	requests := make(chan json.RawMessage)
	go func() {
		defer stop()
		for {
			var v json.RawMessage
			if d.Decode(&v) != nil {
				return
			}
			select {
			case requests <- v:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		var request json.RawMessage
		select {
		case request = <-requests:
		case <-ctx.Done():
			return ctx.Err()
		}
		call := gjson.ParseBytes(request)
		if call.Get("video_id").String() != "clip" || call.Get("execution").String() != "client" {
			return errors.New("unexpected video request")
		}
		out := f.metadata
		switch call.Get("type").String() {
		case "video_metadata_call":
		case "video_read_call":
			job, cancel := context.WithTimeout(ctx, 30*time.Second)
			// A closed parent stream cancels the FFmpeg subprocess before its deadline.
			out, err = f.read(job, call)
			cancel()
			if err != nil {
				return err
			}
		default:
			return errors.New("unexpected tool")
		}
		resp, err := send(raw(map[string]any{"id": call.Get("call_id").String(), "output": out}))
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != 204 {
			return errors.New("decoder session expired")
		}
	}
}
func (s *mediaSession) decode(ctx context.Context, call gjson.Result) (json.RawMessage, error) {
	j := mediaJob{[]byte(call.Raw), make(chan []byte), ctx}
	fail := errors.New("decoder disconnected or timed out")
	select {
	case s.jobs <- j:
	case <-s.done:
		return nil, fail
	case <-ctx.Done():
		return nil, fail
	}
	select {
	case p := <-j.reply:
		if gjson.GetBytes(p, "id").String() != call.Get("call_id").String() || !gjson.GetBytes(p, "output").IsObject() {
			return nil, fail
		}
		return raw(map[string]any{"type": call.Get("type").String() + "_output", "call_id": call.Get("call_id").String(), "execution": "client", "status": "completed", "output": json.RawMessage(gjson.GetBytes(p, "output").Raw)}), nil
	case <-s.done:
		return nil, fail
	case <-ctx.Done():
		return nil, fail
	}
}
func (b *Bridge) mediaRequest(w http.ResponseWriter, r *http.Request, e *Event, body []byte) bool {
	x := gjson.ParseBytes(body)
	items := x.Get("input").Array()
	var id string
	pos := -1
	idx := -1
	for i, item := range items {
		if item.Get("role").String() != "user" {
			continue
		}
		for j, c := range item.Get("content").Array() {
			if c.Get("type").String() != "input_text" {
				continue
			}
			if m := marker.FindStringSubmatch(strings.TrimSpace(c.Get("text").String())); m != nil {
				if id != "" {
					fail(w, e, 422, "one video per thread")
					return true
				}
				id = m[1]
				pos = i
				idx = j
			}
		}
	}
	if pos < 0 {
		return false
	}
	e.Kind = "video"
	e.Route = "video_read"
	b.metrics.describe(e, r, x)
	b.media.Lock()
	s := b.media.sessions[id]
	b.media.Unlock()
	if s == nil || !x.Get("stream").Bool() || x.Get("store").Bool() || e.session == "" {
		fail(w, e, 422, "video requires paired reader, stream, store=false and session")
		return true
	}
	select {
	case s.busy <- struct{}{}:
		defer func() { <-s.busy }()
	default:
		fail(w, e, 409, "video thread busy")
		return true
	}
	if s.owner != "" && s.owner != e.session {
		fail(w, e, 409, "video belongs to a different thread or model")
		return true
	}
	s.owner = e.session
	var history, staged []json.RawMessage
	prefix := ""
	for i, item := range items {
		original := item.Raw
		if i == pos {
			content := item.Get("content").Array()
			chunks := []json.RawMessage{raw(map[string]string{"type": "input_video_reference", "execution": "client", "video_id": "clip"})}
			for j, c := range content {
				if j == idx {
					text := marker.ReplaceAllString(strings.TrimSpace(c.Get("text").String()), "")
					patch, _ := sjson.Set(c.Raw, "text", strings.TrimSpace(text))
					chunks = append(chunks, json.RawMessage(patch))
				} else {
					chunks = append(chunks, json.RawMessage(c.Raw))
				}
			}
			original, _ = sjson.SetRaw(original, "content", string(raw(chunks)))
		}
		history = append(history, json.RawMessage(original))
		prefix = b.metrics.hash(prefix, original)
		if group, ok := s.pairs[prefix]; ok {
			history = append(history, group...)
		}
	}
	if x.Get(`tools.#(type=="video_read")`).Exists() {
		fail(w, e, 422, "video tool already present")
		return true
	}
	key := "tools.-1"
	if !x.Get("tools").IsArray() {
		key = "tools.0"
	}
	base, err := sjson.SetRawBytes(body, key, []byte(`{"type":"video_read","execution":"client"}`))
	if err != nil {
		fail(w, e, 422, "video tool insertion")
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 255*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	seen := map[string]bool{}
	for step := 0; step < 6; step++ {
		before := time.Now()
		d, err := sjson.SetRawBytes(base, "input", raw(history))
		if err != nil || len(d) > 64<<20 {
			fail(w, e, 413, "media history budget")
			return true
		}
		res, err := b.upstream(r, "/codex/responses", bytes.NewReader(d), int64(len(d)), false, "")
		if err != nil {
			fail(w, e, 502, "media upstream unavailable")
			return true
		}
		if res.StatusCode != 200 {
			defer res.Body.Close()
			b.relay(w, res, e, cancel)
			return true
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 24<<20))
		res.Body.Close()
		var es events
		es.Write(data)
		es.finish()
		if err != nil || len(data) >= 24<<20 || !es.success() || es.final.Get("model").String() != e.Model {
			fail(w, e, 502, "video stream failed or model mismatch")
			return true
		}
		var calls []gjson.Result
		mixed := ""
		for _, it := range es.final.Get("output").Array() {
			switch it.Get("type").String() {
			case "video_read_call", "video_metadata_call":
				calls = append(calls, it)
			case "reasoning":
			case "message":
				// Codex can precede a tool call with a commentary message.
				// Keep the message paired with the hidden call for model replay.
				if it.Get("phase").String() == "final_answer" {
					mixed = "final_answer"
				}
			default:
				mixed = modelName(it.Get("type").String())
			}
		}
		if len(calls) == 0 {
			if len(staged) > 0 {
				s.pairs[prefix] = append(s.pairs[prefix], staged...)
				for _, p := range staged {
					s.size += len(p)
				}
			}
			res.Body = io.NopCloser(bytes.NewReader(data))
			b.relay(w, res, e, cancel)
			return true
		}
		if mixed != "" || len(calls) > 4 {
			fail(w, e, 422, "mixed video and ordinary tool output "+mixed)
			return true
		}
		sub := *e
		sub.State = "ok"
		sub.Code = 200
		sub.Route = "video-tool"
		b.metrics.usage(&sub, es.final)
		b.metrics.record(sub, before)
		for _, it := range es.final.Get("output").Array() {
			staged = append(staged, json.RawMessage(it.Raw))
			history = append(history, json.RawMessage(it.Raw))
		}
		for _, call := range calls {
			cid := call.Get("call_id").String()
			if cid == "" || seen[cid] || call.Get("video_id").String() != "clip" || call.Get("execution").String() != "client" {
				fail(w, e, 502, "invalid media call")
				return true
			}
			seen[cid] = true
			out, err := s.decode(ctx, call)
			if err != nil {
				fail(w, e, 502, "video decode failed")
				return true
			}
			staged = append(staged, out)
			history = append(history, out)
		}
		n := s.size
		for _, item := range staged {
			n += len(item)
		}
		if n > 64<<20 {
			fail(w, e, 413, "media history full")
			return true
		}
	}
	fail(w, e, 502, "video round limit")
	return true
}
