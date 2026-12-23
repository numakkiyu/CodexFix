package main

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//go:embed dashboard.html
var html string

func valid(p Policy) bool {
	for _, s := range []string{p.Search, p.Auxiliary} {
		if s != "auto" && s != "native" && s != "bridge" {
			return false
		}
	}
	return true
}
func (b *Bridge) dashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method == "GET" && r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, html)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		http.Error(w, "denied", 403)
		return
	}
	if r.Method == "POST" {
		if r.Header.Get("Origin") != "http://"+panel || r.Header.Get("Sec-Fetch-Site") != "same-origin" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "origin", 403)
			return
		}
		var p Policy
		if r.URL.Path == "/settings" {
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			d.DisallowUnknownFields()
			var wire struct {
				Policy
				Standard string
			} // legacy 0.1.1 dashboard
			if d.Decode(&wire) != nil || !valid(wire.Policy) || d.Decode(new(any)) != io.EOF {
				http.Error(w, "settings", 400)
				return
			}
			p = wire.Policy

		} else if r.URL.Path != "/recheck" {
			http.NotFound(w, r)
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if r.URL.Path == "/settings" {
			data, _ := json.Marshal(p)
			if b.dir != "" && (os.MkdirAll(b.dir, 0700) != nil || writePrivate(filepath.Join(b.dir, "settings.json"), data) != nil) {
				http.Error(w, "save", 500)
				return
			}
			b.policy = p
		}
		b.nextProbe = make(map[string]time.Time)
		b.states = make(map[string]string)
		w.WriteHeader(204)
		return
	}
	if r.Method != "GET" || r.URL.Path != "/status" {
		http.NotFound(w, r)
		return
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	b.mu.Lock()
	p := b.policy
	states := map[string]string{}
	for k, v := range b.states {
		states[k] = v
	}
	b.mu.Unlock()
	b.metrics.Lock()
	data, _ := json.Marshal(map[string]any{"version": version, "policy": p, "states": states, "history": b.metrics.History, "totals": b.metrics.Totals, "heap": mem.HeapAlloc, "active": len(b.limit)})
	b.metrics.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}
