// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PinnedVersion is the supported Typst CLI version.
const PinnedVersion = "0.15.1"

const (
	probeTimeout    = 3 * time.Second
	outputLimit     = 64 << 10
	reportSelector  = "selector(<atlas-block>).or(<atlas-end>)"
	mainFile        = "main.typ"
	pdfFile         = "out.pdf"
	privateDirMode  = 0o700
	privateFileMode = 0o600
)

var (
	// ErrTooLarge indicates the compiled PDF exceeded its byte limit.
	ErrTooLarge = errors.New("typst PDF exceeds byte limit")
	// ErrTooManyPages indicates the report exceeded its physical page limit.
	ErrTooManyPages = errors.New("typst PDF exceeds page limit")
	// ErrTimeout indicates the render budget or caller deadline expired.
	ErrTimeout = errors.New("typst render timed out")
	// ErrUnavailable indicates the executable failed its startup checks.
	ErrUnavailable = errors.New("typst renderer unavailable")
	// ErrCompile indicates a failure preparing, compiling, or reporting the document.
	ErrCompile = errors.New("typst render failed")
)

var versionPattern = regexp.MustCompile(`^typst ([0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?)(?:\s|$)`)

// UnavailableReason describes why the startup probe failed.
type UnavailableReason string

const (
	// Missing indicates the binary is unset or could not be run successfully.
	Missing UnavailableReason = "missing"
	// VersionMismatch indicates an unexpected version or incompatible build.
	VersionMismatch UnavailableReason = "version_mismatch"
)

// Status describes the renderer's startup availability for health and metrics reporting.
type Status struct {
	Available    bool
	Reason       UnavailableReason
	FoundVersion string
}

// Input supplies a trusted application template and its per-document inputs.
type Input struct {
	Template []byte
	Data     any
	// Assets contains files keyed by slash-separated paths relative to assets/.
	Assets map[string][]byte
	// CreationTime controls Typst's clock and PDF timestamp. Zero means the Unix epoch.
	CreationTime time.Time
}

// BlockPage gives the first physical page of a block.
type BlockPage struct {
	ID   string `json:"id"`
	Page int    `json:"page"`
}

// Result contains a compiled PDF and its page report.
type Result struct {
	PDF       []byte
	PageCount int
	Blocks    []BlockPage
}

// Renderer compiles documents using a Typst binary checked at construction.
// A Renderer can be used concurrently.
type Renderer struct {
	opts             *options
	status           Status
	embeddedFontFlag bool
	run              commandRunner
}

// New checks the configured executable. Missing and incompatible executables
// produce an unavailable renderer. Invalid options, process slot wait failures,
// and probe cleanup failures return an error.
func New(ctx context.Context, opts ...Option) (*Renderer, error) {
	return newRenderer(ctx, runCommand, opts...)
}

func newRenderer(ctx context.Context, run commandRunner, opts ...Option) (*Renderer, error) {
	cfg := newOptions(opts...)
	if cfg.tempDir == "" {
		cfg.tempDir = os.TempDir()
	}
	if cfg.timeout <= 0 || cfg.maxPDFBytes <= 0 || cfg.maxPDFBytes > math.MaxInt64-outputLimit ||
		cfg.maxPages <= 0 || cfg.concurrency <= 0 || cfg.memoryBytes == 0 {
		return nil, errors.New("typst limits must be positive and within range")
	}
	if !filepath.IsAbs(cfg.tempDir) || (cfg.binaryPath != "" && !filepath.IsAbs(cfg.binaryPath)) ||
		(cfg.binaryPath != "" && !filepath.IsAbs(cfg.fontPath)) || strings.ContainsRune(cfg.fontPath, filepath.ListSeparator) {
		return nil, errors.New("typst requires absolute binary, font, and temporary paths and one font directory")
	}
	r := &Renderer{opts: cfg, run: run}
	status, embeddedFontFlag, err := r.probe(ctx)
	if err != nil {
		return nil, err
	}
	r.status, r.embeddedFontFlag = status, embeddedFontFlag
	if !r.status.Available {
		cfg.logger.ErrorContext(ctx, "typst renderer unavailable", "reason", r.status.Reason,
			"pinned_version", PinnedVersion, "found_version", r.status.FoundVersion)
	}
	return r, nil
}

// Availability returns the cached startup result.
func (r *Renderer) Availability() Status { return r.status }

func (r *Renderer) probe(ctx context.Context) (status Status, embeddedFontFlag bool, err error) {
	status = Status{Reason: Missing}
	if r.opts.binaryPath == "" || !platformSupported || os.Getenv(helperEnv) == helperValue {
		return status, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if waitErr := renderSlots.acquire(ctx, r.opts.concurrency); waitErr != nil {
		return status, false, waitErr
	}
	defer renderSlots.release(r.opts.concurrency)

	dir, err := os.MkdirTemp(r.opts.tempDir, "atlas-typst-")
	if err != nil {
		return status, false, nil
	}
	defer func() {
		if !r.cleanup(ctx, dir, "probe") {
			err = ErrCompile
		}
	}()
	cmd := command{path: r.opts.binaryPath, dir: dir, args: []string{"--version"}}
	output, err := r.run(ctx, cmd)
	if err != nil {
		return status, false, nil
	}
	status.Reason = VersionMismatch
	if match := versionPattern.FindSubmatch(output); len(match) > 0 && len(match[1]) <= 64 {
		status.FoundVersion = string(match[1])
	}
	if status.FoundVersion != PinnedVersion {
		return status, false, nil
	}
	cmd.args = []string{"compile", "--help"}
	help, err := r.run(ctx, cmd)
	if err != nil {
		return status, false, nil
	}
	hasFlag := bytes.Contains(help, []byte("--ignore-embedded-fonts"))
	if !hasFlag {
		cmd.args = []string{"info", "--format", "json"}
		info, err := r.run(ctx, cmd)
		var build struct {
			Fonts struct {
				Embedded *bool `json:"embedded"`
			} `json:"fonts"`
		}
		if err != nil || json.Unmarshal(info, &build) != nil || build.Fonts.Embedded == nil || *build.Fonts.Embedded {
			return status, false, nil
		}
	}
	return Status{Available: true, FoundVersion: status.FoundVersion}, hasFlag, nil
}

// Render compiles a PDF and returns its physical page count and block start pages.
func (r *Renderer) Render(ctx context.Context, input Input) (Result, error) {
	if !r.status.Available {
		return Result{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, r.opts.timeout)
	defer cancel()
	if err := renderSlots.acquire(ctx, r.opts.concurrency); err != nil {
		return Result{}, renderError(err)
	}
	defer renderSlots.release(r.opts.concurrency)
	result, err := r.render(ctx, input)
	if ctx.Err() != nil {
		return Result{}, renderError(ctx.Err())
	}
	return result, err
}

func renderError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	return err
}

func (r *Renderer) render(ctx context.Context, input Input) (result Result, err error) {
	dir, err := os.MkdirTemp(r.opts.tempDir, "atlas-typst-")
	if err != nil {
		return Result{}, ErrCompile
	}
	defer func() {
		if !r.cleanup(ctx, dir, "render") && err == nil {
			result, err = Result{}, ErrCompile
		}
	}()
	if err = prepare(ctx, dir, input); err != nil {
		return Result{}, ErrCompile
	}
	timestamp := int64(0)
	if !input.CreationTime.IsZero() {
		timestamp = input.CreationTime.Unix()
	}
	if timestamp < 0 {
		return Result{}, ErrCompile
	}

	pdf := filepath.Join(dir, pdfFile)
	_, err = r.invoke(ctx, dir, timestamp, "compile", pdf)
	// A write at RLIMIT_FSIZE can leave a partial file before returning EFBIG.
	size, statErr := os.Stat(pdf)
	if errors.Is(err, errFileSize) || (statErr == nil && size.Size() > r.opts.maxPDFBytes) {
		return Result{}, ErrTooLarge
	}
	if err != nil || statErr != nil || !size.Mode().IsRegular() || size.Size() == 0 {
		return Result{}, ErrCompile
	}
	report, err := r.invoke(ctx, dir, timestamp, "query", reportSelector)
	if errors.Is(err, errFileSize) {
		return Result{}, ErrTooLarge
	}
	if err != nil {
		return Result{}, ErrCompile
	}
	result, err = parseReport(report, r.opts.maxPages)
	if err != nil {
		return Result{}, err
	}
	file, err := os.Open(pdf)
	if err != nil {
		return Result{}, ErrCompile
	}
	defer func() { _ = file.Close() }()
	result.PDF, err = io.ReadAll(io.LimitReader(file, r.opts.maxPDFBytes+1))
	if err != nil {
		return Result{}, ErrCompile
	}
	if int64(len(result.PDF)) > r.opts.maxPDFBytes {
		return Result{}, ErrTooLarge
	}
	return result, nil
}

func (r *Renderer) cleanup(ctx context.Context, dir, operation string) bool {
	if err := os.RemoveAll(dir); err != nil {
		r.opts.logger.ErrorContext(ctx, "typst working directory cleanup failed", "operation", operation)
		return false
	}
	return true
}

func prepare(ctx context.Context, dir string, input Input) error {
	data, err := json.Marshal(input.Data, json.Deterministic(true))
	if err != nil {
		return err
	}
	for _, name := range []string{"packages", "package-cache"} {
		if err := os.Mkdir(filepath.Join(dir, name), privateDirMode); err != nil {
			return err
		}
	}
	files := map[string][]byte{mainFile: input.Template, "data.json": data}
	for name, content := range input.Assets {
		if name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, '\\') {
			return ErrCompile
		}
		files[filepath.Join("assets", filepath.FromSlash(name))] = content
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), privateDirMode); err != nil {
			return err
		}
		if err := os.WriteFile(path, files[name], privateFileMode); err != nil {
			return err
		}
	}
	return nil
}

func (r *Renderer) invoke(ctx context.Context, dir string, timestamp int64, action, lastArg string) ([]byte, error) {
	epoch := strconv.FormatInt(timestamp, 10)
	args := []string{action, "--root", dir, "--font-path", r.opts.fontPath, "--ignore-system-fonts"}
	if r.embeddedFontFlag {
		args = append(args, "--ignore-embedded-fonts")
	}
	args = append(args, "--package-path", filepath.Join(dir, "packages"),
		"--package-cache-path", filepath.Join(dir, "package-cache"),
		"--creation-timestamp", epoch, filepath.Join(dir, mainFile), lastArg)
	cmd := command{
		path: r.opts.binaryPath, dir: dir, args: args, epoch: epoch,
		memoryBytes: r.opts.memoryBytes, fileBytes: uint64(r.opts.maxPDFBytes + outputLimit),
	}
	output, err := r.run(ctx, cmd)
	if err != nil && ctx.Err() == nil {
		if failure, ok := errors.AsType[*processError](err); ok {
			r.opts.logger.DebugContext(ctx, "typst process failed",
				"operation", action, "exit_status", failure.exitCode, "stderr_bytes", failure.stderrBytes)
		}
	}
	return output, err
}

// slots enforces the lowest limit of the active renders and the incoming render.
type slots struct {
	mu      sync.Mutex
	active  int
	limits  map[int]int
	changed chan struct{}
}

var renderSlots = slots{limits: make(map[int]int), changed: make(chan struct{})}

func (s *slots) acquire(ctx context.Context, limit int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		maximum := limit
		for active := range s.limits {
			maximum = min(maximum, active)
		}
		if s.active < maximum {
			s.active++
			s.limits[limit]++
			s.mu.Unlock()
			return nil
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (s *slots) release(limit int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	s.limits[limit]--
	if s.limits[limit] == 0 {
		delete(s.limits, limit)
	}
	close(s.changed)
	s.changed = make(chan struct{})
}
