// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"log/slog"
	"time"
)

//go:generate go tool optgen generate

const (
	defaultTimeout     = 30 * time.Second
	defaultMaxPDFBytes = 3 << 20
	defaultMaxPages    = 200
	defaultConcurrency = 2
	defaultMemoryBytes = 1 << 30
)

// options configures a Renderer.
type options struct {
	// binaryPath is the absolute path to the pinned Typst executable.
	binaryPath string
	// fontPath is the absolute path to the directory of deployment fonts.
	fontPath string
	// tempDir is the absolute parent directory for working directories.
	tempDir string
	// timeout bounds a render, including time waiting for a process slot.
	timeout time.Duration `optgen:"default=defaultTimeout"`
	// maxPDFBytes bounds the returned PDF size.
	maxPDFBytes int64 `opt:"MaxPDFBytes" optgen:"default=defaultMaxPDFBytes"`
	// maxPages bounds the physical page count.
	maxPages int `optgen:"default=defaultMaxPages"`
	// concurrency bounds concurrent Typst work in the process.
	concurrency int `optgen:"default=defaultConcurrency"`
	// memoryBytes bounds the Typst address space on Linux.
	memoryBytes uint64 `optgen:"default=defaultMemoryBytes"`
	// allowEmbeddedFonts retains Typst's embedded fonts for tests only.
	allowEmbeddedFonts bool
	// logger receives startup failures and sanitized process failure diagnostics.
	logger *slog.Logger `optgen:"default=slog.Default(),notnil"`
}
