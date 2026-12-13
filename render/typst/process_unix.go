// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

//go:build linux || darwin

package typst

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const (
	platformSupported = true
	pdfOpenFlags      = syscall.O_NONBLOCK
	pipeWaitDelay     = 100 * time.Millisecond
	// Typst 0.15.1 emits this detached diagnostic when PDF writing returns EFBIG.
	fileSizeDiagnostic = "error: failed to write PDF file (File too large (os error 27))\n"
)

// processStderr recognizes Typst's detached diagnostic without retaining document text.
type processStderr struct {
	count    int64
	matched  int // Matched bytes at the current line start, or -1 after a mismatch.
	fileSize bool
}

func (s *processStderr) Write(p []byte) (int, error) {
	n := len(p)
	if s.count < 2000 {
		os.Stderr.Write(p[:min(len(p), 2000)])
	}
	s.count += int64(n)
	for len(p) > 0 && !s.fileSize {
		if s.matched >= 0 {
			prefix := fileSizeDiagnostic[s.matched:]
			size := min(len(p), len(prefix))
			if bytes.Equal(p[:size], []byte(prefix[:size])) {
				s.matched += size
				s.fileSize = s.matched == len(fileSizeDiagnostic)
				break
			}
			s.matched = -1
		}
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			break
		}
		s.matched = 0
		p = p[end+1:]
	}
	return n, nil
}

func runCommand(ctx context.Context, spec command) ([]byte, error) {
	path, args, err := childCommand(spec)
	if err != nil {
		return nil, err
	}
	// #nosec G204 -- operator-configured absolute executable and fixed internal arguments.
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = spec.dir
	cmd.Env = childEnvironment(spec.dir, spec.epoch)
	if useHelper {
		cmd.Env = append(cmd.Env, helperEnv+"="+helperValue)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(killErr, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return killErr
	}
	cmd.WaitDelay = pipeWaitDelay
	var stdout boundedOutput
	var stderr processStderr
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == nil && stdout.count <= outputLimit {
		return stdout.buffer.Bytes(), nil
	}
	failure := &processError{exitCode: -1, stderrBytes: stderr.count}
	if cmd.ProcessState != nil {
		failure.exitCode = cmd.ProcessState.ExitCode()
		if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signal() == syscall.SIGXFSZ {
			failure.cause = errFileSize
		}
	}
	// Typst uses status 1 for a reported compiler error. A signal or a failure
	// draining the pipes must not inherit a diagnostic written before that failure.
	if errors.Is(err, syscall.EFBIG) || (failure.exitCode == 1 && len(spec.args) > 0 &&
		spec.args[0] == compileCommand && stderr.fileSize) {
		failure.cause = errFileSize
	}
	return nil, failure
}

func childEnvironment(dir, epoch string) []string {
	return []string{"HOME=" + dir, "SOURCE_DATE_EPOCH=" + epoch,
		// In pinned Typst, an unreadable custom CA aborts downloads before connecting.
		"TYPST_CERT=" + filepath.Join(dir, "disabled-network.pem")}
}
