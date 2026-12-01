// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

//go:build linux || darwin

package typst

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const processFixture = "atlas-typst-process-fixture"

func TestMain(m *testing.M) {
	RunHelper()
	if len(os.Args) == 3 && os.Args[1] == processFixture {
		os.Exit(runFixture(os.Args[2]))
	}
	os.Exit(m.Run())
}

func runFixture(action string) int {
	switch action {
	case "parent":
		cmd := exec.Command(os.Args[0], processFixture, "descendant")
		if err := cmd.Run(); err != nil {
			return 1
		}
	case "descendant":
		lock, err := os.Create("descendant.lock")
		if err != nil {
			return 1
		}
		defer func() { _ = lock.Close() }()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil || os.WriteFile("ready", nil, 0o600) != nil {
			return 1
		}
		time.Sleep(30 * time.Second)
	case "output":
		large := strings.Repeat("x", outputLimit+1)
		_, _ = fmt.Fprint(os.Stderr, large)
		_, _ = fmt.Fprint(os.Stdout, large)
	}
	return 0
}

func TestProcessGroupCancellation(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runCommand(ctx, command{path: self, dir: dir, args: []string{processFixture, "parent"}})
		done <- err
	}()

	waitFor(t, "descendant to acquire its lock", func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	})
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("canceled command succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled command did not return")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "descendant.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	waitFor(t, "canceled descendant to release its lock", func() bool {
		return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
	})
}

func TestProcessOutputLimit(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	output, err := runCommand(ctx, command{path: self, dir: t.TempDir(), args: []string{processFixture, "output"}})
	failure, ok := errors.AsType[*processError](err)
	// Coverage-instrumented fixture processes can emit an extra stderr diagnostic.
	if len(output) != 0 || !ok || failure.stderrBytes < outputLimit+1 || failure.exitCode != 0 {
		t.Errorf("oversize command output returned %d bytes, failure %+v", len(output), failure)
	}
}

func waitFor(t *testing.T, condition string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", condition)
}
