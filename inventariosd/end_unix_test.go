//go:build unix

package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

func TestClosingTheWindowEndsInventariosd(t *testing.T) {
	if os.Getenv("INVENTARIOSD_TEST_SIGHUP") == "" && signal.Ignored(syscall.SIGHUP) {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGHUP)
		defer signal.Stop(ch)
		cmd := exec.Command(os.Args[0], "-test.run=^TestClosingTheWindowEndsInventariosd$")
		cmd.Env = append(os.Environ(), "INVENTARIOSD_TEST_SIGHUP=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("SIGHUP child test failed: %v\n%s", err, out)
		}
		return
	}
	ctx, stop := untilAskedToEnd(context.Background())
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGHUP did not end inventariosd")
	}
}

func TestNohupKeepsInventariosdRunning(t *testing.T) {
	if os.Getenv("INVENTARIOSD_TEST_UNDER_NOHUP") != "" {
		ctx, stop := untilAskedToEnd(context.Background())
		defer stop()
		_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
		select {
		case <-ctx.Done():
			os.Exit(3)
		case <-time.After(300 * time.Millisecond):
			os.Exit(0)
		}
	}
	nohup, err := exec.LookPath("nohup")
	if err != nil {
		t.Skip("no nohup on this computer")
	}
	cmd := exec.Command(nohup, os.Args[0], "-test.run=^TestNohupKeepsInventariosdRunning$")
	cmd.Env = append(os.Environ(), "INVENTARIOSD_TEST_UNDER_NOHUP=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("SIGHUP ended an inventariosd started under nohup: %v\n%s", err, out)
	}
}
