package main

import (
	"context"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"syscall"
)

const systemDir = `C:\ProgramData\CodexFix`

func exclusive(_, _ string, c syscall.RawConn) error {
	var e error
	if err := c.Control(func(fd uintptr) { e = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, -5, 1) }); err != nil {
		return err
	}
	return e
}
func elevated() bool {
	return func() bool {
		t := windows.GetCurrentProcessToken()
		u, e := t.GetTokenUser()
		return e != nil || u.User.Sid.IsWellKnown(windows.WinLocalSystemSid) || t.IsElevated()
	}()
}

type winService struct{}

func (winService) Execute(_ []string, changes <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runService(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-changes:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			}
		case <-done:
			return true, 2
		}
	}
}
func service(context.Context) error { return svc.Run("CodexFix", winService{}) }
