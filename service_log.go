package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"
)

var errHealth = errors.New("loopback health check failed")
var errSettings = errors.New("invalid settings")

// Only fixed categories go to disk. Never write raw errors, stacks, headers,
// resource paths or request bytes, even on a failed service startup.
func serviceFailure(dir string, err error) {
	if err == nil {
		return
	}
	tag := "service_exit"
	var op *net.OpError
	switch {
	case errors.Is(err, errHealth):
		tag = "health_check_failed"
	case errors.Is(err, errSettings):
		tag = "invalid_settings"
	case errors.As(err, &op) && op.Op == "listen":
		tag = "listen_failed"
	case errors.Is(err, os.ErrPermission):
		tag = "access_denied"
	}
	file := filepath.Join(dir, "service.log")
	var data []byte
	if info, e := os.Lstat(file); e == nil {
		if !info.Mode().IsRegular() {
			return
		}
		if info.Size() >= 65536 {
			if os.Rename(file, file+".1") != nil {
				return
			}
		} else {
			data, e = os.ReadFile(file)
			if e != nil {
				return
			}
		}
	}
	line := time.Now().UTC().Format(time.RFC3339) + " " + version + " " + tag + "\n"
	_ = writePrivate(file, append(data, line...))
}
func runService(ctx context.Context) error {
	err := application(ctx, systemDir)
	serviceFailure(systemDir, err)
	return err
}
