package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestReaderHistory(t *testing.T) {
	var n atomic.Int32
	b := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		turn := n.Add(1)
		x := gjson.ParseBytes(buf)
		if strings.Contains(string(buf), "cfvideo:") || x.Get("tools.0.type").String() != "video_read" || x.Get("input.0.content.0.video_id").String() != "clip" || x.Get("reasoning.context").String() != "all_turns" {
			t.Error("media request shape")
		}
		item := `{"type":"message","content":[{"type":"output_text","text":"123"}]}`
		if turn == 1 {
			item = `{"type":"message","phase":"commentary","content":[]},{"type":"video_metadata_call","call_id":"v1","video_id":"clip","execution":"client"}`
		} else if x.Get("input.3.type").String() != "video_metadata_call_output" || x.Get("input.3.call_id").String() != "v1" {
			t.Error("incomplete tool history")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"model":"m","status":"completed","output":[%s]}}

`, item)
	})
	srv := httptest.NewServer(b.guard(false))
	defer srv.Close()
	id := randomID()[:32]
	request := func(body string) *http.Request {
		r, _ := http.NewRequest("POST", srv.URL+"/local/media", strings.NewReader(body))
		r.Host = api
		r.Header.Set("X-CodexFix-Reader", id)
		return r
	}
	client := http.Client{Timeout: 4 * time.Second}
	res, err := client.Do(request(""))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	var hello map[string]bool
	if dec.Decode(&hello) != nil || !hello["ready"] {
		t.Fatal("failed pairing")
	}
	done := make(chan bool, 1)
	go func() {
		var call json.RawMessage
		if dec.Decode(&call) != nil || strings.Contains(string(call), "Bearer") {
			done <- false
			return
		}
		req := request(`{"id":"v1","output":{"duration_seconds":7}}`)
		req.Header.Set("X-CodexFix-Result", "1")
		reply, err := client.Do(req)
		if err != nil {
			done <- false
			return
		}
		reply.Body.Close()
		done <- reply.StatusCode == 204
	}()
	body := fmt.Sprintf(`{"model":"m","prompt_cache_key":"threadA","reasoning":{"context":"all_turns"},"store":false,"stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"[[cfvideo:%s]] read video"}]}]}`, id)
	if w := invoke(b, "/codex/responses", body, lite, "true"); w.Code != 200 || strings.Contains(w.Body.String(), "metadata_call") {
		t.Fatal(w.Code)
	}
	if !<-done {
		t.Fatal("failed decoder reply")
	}
	if w := invoke(b, "/codex/responses", body, lite, "true", "Authorization", "Bearer second-account"); w.Code != 409 {
		t.Fatal("cross-account access")
	}
	follow := strings.TrimSuffix(body, "]}") + `,{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`
	if w := invoke(b, "/codex/responses", follow, lite, "true"); w.Code != 200 || n.Load() != 3 {
		t.Fatal("follow-up")
	}
}
