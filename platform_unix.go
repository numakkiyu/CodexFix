//go:build !windows

package main

import (
	"context"
	"os"
	"syscall"
)

const systemDir = "/Library/Application Support/CodexFix"

func exclusive(_, _ string, _ syscall.RawConn) error { return nil }
func elevated() bool                                 { return os.Geteuid() == 0 }
func service(ctx context.Context) error              { return runService(ctx) }
