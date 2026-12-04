// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"bytes"
	"context"
	"errors"
)

const (
	helperEnv      = "GO_ATLAS_TYPST_HELPER"
	helperValue    = "1"
	compileCommand = "compile"
)

var errFileSize = errors.New("typst process exceeded file size limit")

type command struct {
	path        string
	dir         string
	args        []string
	epoch       string
	memoryBytes uint64
	fileBytes   uint64
}

type commandRunner func(context.Context, command) ([]byte, error)

type processError struct {
	exitCode    int
	stderrBytes int64
	cause       error
}

func (e *processError) Error() string { return "typst child process failed" }
func (e *processError) Unwrap() error { return e.cause }

type boundedOutput struct {
	buffer bytes.Buffer
	count  int64
}

func (o *boundedOutput) Write(p []byte) (int, error) {
	kept := min(len(p), outputLimit-o.buffer.Len())
	_, _ = o.buffer.Write(p[:kept])
	o.count += int64(len(p))
	return len(p), nil
}
