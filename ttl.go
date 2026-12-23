package main

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

// Inspect only the pre-generation frames for the known, explicit unsupported TTL response.
// A retry is forbidden once any other event (including response.created) has arrived.
func rejectedTTL(res *http.Response) bool {
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
		return false
	}
	original := res.Body
	var saved bytes.Buffer
	defer func() { res.Body = &prefixed{io.MultiReader(&saved, original), original} }()
	accepted, rejected := false, false
	s := events{on: func(x gjson.Result) {
		switch x.Get("type").String() {
		case "codex.rate_limits":
		case "response.failed":
			if x.Get("response.error.code").String() == "invalid_request_error" && x.Get("response.error.message").String() == "prompt_cache_options is not supported on this model" && !x.Get("response.output.0").Exists() {
				rejected = true
			} else {
				accepted = true
			}
		default:
			accepted = true
		}
	}}
	buf := make([]byte, 4096)
	for saved.Len() < 32768 {
		n, err := original.Read(buf)
		saved.Write(buf[:n])
		s.Write(buf[:n])
		if accepted {
			return false
		}
		if rejected {
			return true
		}
		if err != nil {
			return false
		}
	}
	return false
}
