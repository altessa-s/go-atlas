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
	pipeWaitDelay     = 100 * time.Millisecond
	// Typst 0.15.1 emits this detached diagnostic when PDF writing returns EFBIG.
	fileSizeDiagnostic = "error: failed to write PDF file (File too large (os error 27))\n"
)

func runCommand(ctx context.Context, spec command) ([]byte, error) {
	path, args, err := childCommand(spec)
	if err != nil {
		return nil, err
	}
	// #nosec G204 -- operator-configured absolute executable and fixed internal arguments.
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = spec.dir
	cmd.Env = []string{"HOME=" + spec.dir, "SOURCE_DATE_EPOCH=" + spec.epoch,
		// In pinned Typst, an unreadable custom CA aborts downloads before connecting.
		"TYPST_CERT=" + filepath.Join(spec.dir, "disabled-network.pem")}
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
	var stdout, stderr boundedOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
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
	if errors.Is(err, syscall.EFBIG) || (err != nil && spec.args[0] == "compile" &&
		bytes.HasPrefix(stderr.buffer.Bytes(), []byte(fileSizeDiagnostic))) {
		failure.cause = errFileSize
	}
	return nil, failure
}
