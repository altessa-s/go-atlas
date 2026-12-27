// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const validReport = `[{"func":"metadata","label":"<atlas-block>","value":{"id":"one","page":1}},
{"func":"metadata","label":"<atlas-end>","value":{"page":3}}]`

func TestStartup(t *testing.T) {
	if !platformSupported {
		t.Skip("Typst runner is unavailable on this platform")
	}
	for _, tc := range []struct {
		name, version, help, info string
		versionErr                error
		want                      Status
	}{
		{name: "missing", versionErr: os.ErrNotExist, want: Status{Reason: Missing}},
		{name: "mismatch", version: "typst 0.15.2 (abc)", want: Status{Reason: VersionMismatch, FoundVersion: "0.15.2"}},
		{name: "prerelease", version: "typst 0.15.1-rc.1", want: Status{Reason: VersionMismatch, FoundVersion: "0.15.1-rc.1"}},
		{name: "missing flag", version: "typst " + PinnedVersion, info: `{"fonts":{"embedded":true}}`,
			want: Status{Reason: VersionMismatch, FoundVersion: PinnedVersion}},
		{name: "unverified build", version: "typst " + PinnedVersion, info: `{"fonts":{}}`,
			want: Status{Reason: VersionMismatch, FoundVersion: PinnedVersion}},
		{name: "no embedded fonts", version: "typst " + PinnedVersion, info: `{"fonts":{"embedded":false}}`,
			want: Status{Available: true, FoundVersion: PinnedVersion}},
		{name: "release", version: "typst " + PinnedVersion + " (abc)", help: "--ignore-embedded-fonts",
			want: Status{Available: true, FoundVersion: PinnedVersion}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var versionCalls int
			r := testRenderer(t, func(_ context.Context, cmd command) ([]byte, error) {
				switch cmd.args[0] {
				case "--version":
					versionCalls++
					return []byte(tc.version), tc.versionErr
				case "compile":
					return []byte(tc.help), nil
				case "info":
					return []byte(tc.info), nil
				default:
					t.Fatalf("unexpected startup command: %v", cmd.args)
					return nil, nil
				}
			})
			if got := r.Availability(); got != tc.want {
				t.Errorf("Availability() = %+v, want %+v", got, tc.want)
			}
			if !tc.want.Available {
				if _, err := r.Render(t.Context(), Input{}); !errors.Is(err, ErrUnavailable) {
					t.Errorf("Render() error = %v, want unavailable", err)
				}
			}
			if versionCalls != 1 {
				t.Errorf("version calls = %d, want 1", versionCalls)
			}
		})
	}
}

func TestStartupLogsVersionMismatchOnce(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	r := testRenderer(t, func(context.Context, command) ([]byte, error) {
		return []byte("typst 0.15.2 (untrusted output)"), nil
	}, WithLogger(logger))
	for range 2 {
		_, _ = r.Render(t.Context(), Input{})
	}
	got := logs.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "pinned_version="+PinnedVersion) ||
		!strings.Contains(got, "found_version=0.15.2") || strings.Contains(got, "untrusted output") {
		t.Errorf("unexpected startup log: %q", got)
	}
}

func TestRenderFilesAndArguments(t *testing.T) {
	const raw = `#panic("user text")`
	var workDir string
	var actions []string
	r := testRenderer(t, withProbe(func(_ context.Context, cmd command) ([]byte, error) {
		action := cmd.args[0]
		actions = append(actions, action)
		if cmd.path != "/usr/local/bin/typst" || cmd.epoch != "1700000000" ||
			cmd.memoryBytes != defaultMemoryBytes || cmd.fileBytes != defaultMaxPDFBytes+outputLimit {
			t.Fatalf("unexpected command: %+v", cmd)
		}
		if workDir != "" && cmd.dir != workDir {
			t.Fatalf("query directory = %s, compile directory = %s", cmd.dir, workDir)
		}
		workDir = cmd.dir
		requireMode(t, workDir, 0o700)
		requireFile(t, workDir, "main.typ", "trusted template")
		requireFile(t, workDir, "data.json", `{"author":"Atlas","category":"Reference","status":"Draft","text":"#panic(\"user text\")"}`)
		requireFile(t, workDir, "assets/qr/code.svg", "<svg/>")
		for _, name := range []string{"packages", "package-cache"} {
			entries, err := os.ReadDir(filepath.Join(workDir, name))
			if err != nil || len(entries) != 0 {
				t.Fatalf("%s is not an empty directory: %v, %v", name, entries, err)
			}
		}
		last := reportSelector
		if action == "compile" {
			last = filepath.Join(workDir, pdfFile)
		}
		want := []string{action, "--root", workDir, "--font-path", "/opt/fonts",
			"--ignore-system-fonts", "--ignore-embedded-fonts", "--package-path", filepath.Join(workDir, "packages"),
			"--package-cache-path", filepath.Join(workDir, "package-cache"),
			"--creation-timestamp", "1700000000", filepath.Join(workDir, "main.typ"), last}
		if !slices.Equal(cmd.args, want) {
			t.Fatalf("arguments = %q, want %q", cmd.args, want)
		}
		return fakeRender(cmd)
	}))
	input := Input{Template: []byte("trusted template"),
		Data:   map[string]string{"text": raw, "author": "Atlas", "category": "Reference", "status": "Draft"},
		Assets: map[string][]byte{"qr/code.svg": []byte("<svg/>")}, CreationTime: time.Unix(1700000000, 0)}
	for range 2 {
		workDir = ""
		got, err := r.Render(t.Context(), input)
		want := Result{PDF: []byte("%PDF-test"), PageCount: 3, Blocks: []BlockPage{{ID: "one", Page: 1}}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Render() = %+v, %v, want %+v", got, err, want)
		}
		if _, err := os.Stat(workDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("working directory survived render: %v", err)
		}
	}
	if want := []string{"compile", "query", "compile", "query"}; !slices.Equal(actions, want) {
		t.Errorf("render operations = %v, want %v", actions, want)
	}
}

func TestRenderFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input Input
		opts  []Option
		run   commandRunner
		want  error
	}{
		{name: "byte limit", opts: []Option{WithMaxPDFBytes(3)}, want: ErrTooLarge},
		{name: "page limit uses end label", opts: []Option{WithMaxPages(2)}, want: ErrTooManyPages},
		{name: "asset traversal", input: Input{Assets: map[string][]byte{"../out.pdf": nil}}, want: ErrCompile},
		{name: "asset dot", input: Input{Assets: map[string][]byte{".": nil}}, want: ErrCompile},
		{name: "asset empty", input: Input{Assets: map[string][]byte{"": nil}}, want: ErrCompile},
		{name: "asset backslash", input: Input{Assets: map[string][]byte{`a\b`: nil}}, want: ErrCompile},
		{name: "asset absolute", input: Input{Assets: map[string][]byte{"/abs": nil}}, want: ErrCompile},
		{name: "time before epoch", input: Input{CreationTime: time.Unix(-1, 0)}, want: ErrCompile},
		{name: "JSON failure", input: Input{Data: make(chan int)}, want: ErrCompile},
		{name: "file size signal", run: func(context.Context, command) ([]byte, error) {
			return nil, &processError{cause: errFileSize}
		}, want: ErrTooLarge},
		{name: "query file size signal", run: func(_ context.Context, cmd command) ([]byte, error) {
			if cmd.args[0] == "query" {
				return nil, &processError{cause: errFileSize}
			}
			return fakeRender(cmd)
		}, want: ErrTooLarge},
		{name: "private diagnostics", run: func(context.Context, command) ([]byte, error) {
			return nil, fmt.Errorf("secret document data in child diagnostic")
		}, want: ErrCompile},
		{name: "query shares budget", opts: []Option{WithTimeout(100 * time.Millisecond)}, run: func(ctx context.Context, cmd command) ([]byte, error) {
			if cmd.args[0] == "query" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return fakeRender(cmd)
		}, want: ErrTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := tc.run
			if run == nil {
				run = func(_ context.Context, cmd command) ([]byte, error) { return fakeRender(cmd) }
			}
			r := testRenderer(t, withProbe(run), tc.opts...)
			if _, err := r.Render(t.Context(), tc.input); err != tc.want {
				t.Errorf("Render() error = %v, want %v", err, tc.want)
			}
			entries, err := os.ReadDir(r.opts.tempDir)
			if err != nil || len(entries) != 0 {
				t.Errorf("temporary directories after failure: %v, %v", entries, err)
			}
		})
	}
}

func TestInvalidOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  Option
	}{
		{"relative temporary path", WithTempDir("render-tmp")},
		{"relative binary path", WithBinaryPath("typst")},
		{"relative font path", WithFontPath("fonts")},
		{"font path list", WithFontPath("/opt/fonts" + string(filepath.ListSeparator) + "/extra/fonts")},
		{"zero timeout", WithTimeout(0)},
		{"negative timeout", WithTimeout(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := newRenderer(t.Context(), withProbe(nil),
				WithBinaryPath("/usr/local/bin/typst"), WithFontPath("/opt/fonts"), WithTempDir(t.TempDir()), tc.opt)
			if r != nil || err == nil {
				t.Errorf("New() = %v, %v, want invalid configuration", r, err)
			}
		})
	}
}

func TestStartupTemporaryParent(t *testing.T) {
	if !platformSupported {
		t.Skip("Typst runner is unavailable on this platform")
	}
	parent := filepath.Join(t.TempDir(), "missing")
	r, err := newRenderer(t.Context(), withProbe(nil),
		WithBinaryPath("/usr/local/bin/typst"), WithFontPath("/opt/fonts"), WithTempDir(parent))
	if r != nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("New() = %v, %v, want missing temporary parent error", r, err)
	}
}

func TestStartupDoesNotProbeFromHelper(t *testing.T) {
	t.Setenv(helperEnv, helperValue)
	r := testRenderer(t, func(context.Context, command) ([]byte, error) {
		t.Fatal("a helper process must not start another probe")
		return nil, nil
	})
	if got := r.Availability(); got != (Status{Reason: Missing}) {
		t.Errorf("Availability() = %+v, want missing", got)
	}
}

func TestStartupCanceledProcess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := newRenderer(ctx, func(context.Context, command) ([]byte, error) {
		cancel()
		return nil, context.Canceled
	}, WithBinaryPath("/usr/local/bin/typst"), WithFontPath("/opt/fonts"), WithTempDir(t.TempDir()))
	if platformSupported && (r != nil || !errors.Is(err, context.Canceled)) {
		t.Errorf("New() = %v, %v, want canceled startup", r, err)
	}
}

func TestRenderWaitingDeadlineAndCancellation(t *testing.T) {
	started := make(chan struct{})
	r := testRenderer(t, withProbe(func(ctx context.Context, _ command) ([]byte, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}), WithConcurrency(1))
	other := testRenderer(t, withProbe(func(_ context.Context, _ command) ([]byte, error) {
		return nil, errors.New("waiting render unexpectedly started")
	}), WithTimeout(50*time.Millisecond))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.Render(ctx, Input{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first render did not start")
	}
	if _, err := other.Render(t.Context(), Input{}); err != ErrTimeout {
		t.Errorf("waiting render error = %v, want timeout", err)
	}
	startupCtx, cancelStartup := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelStartup()
	probeOptions := []Option{WithBinaryPath(r.opts.binaryPath), WithFontPath(r.opts.fontPath), WithTempDir(r.opts.tempDir)}
	blocked, err := newRenderer(startupCtx, func(context.Context, command) ([]byte, error) {
		t.Error("startup probe ran while the process slot was busy")
		return nil, os.ErrNotExist
	}, probeOptions...)
	if blocked != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("New() with busy slot = %v, %v, want nil renderer and deadline error", blocked, err)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Errorf("canceled render error = %v, want context.Canceled", err)
	}
	retried, err := newRenderer(t.Context(), withProbe(nil), probeOptions...)
	if err != nil || !retried.Availability().Available {
		t.Errorf("New() after releasing the slot = %v, %v, want available renderer", retried, err)
	}
}

func TestMalformedReport(t *testing.T) {
	for _, report := range []string{
		`not JSON`, `[]`, strings.Split(validReport, ",\n")[0] + "]",
		strings.Replace(validReport, `"page":3`, `"page":0`, 1),
		strings.Replace(validReport, `"page":1`, `"page":4`, 1),
		strings.Replace(validReport, `"label":"<atlas-block>"`, `"label":"<atlas-end>"`, 1),
	} {
		if _, err := parseReport([]byte(report), 3); err != ErrCompile {
			t.Errorf("parseReport(%q) error = %v, want compile failure", report, err)
		}
	}
}

func testRenderer(t *testing.T, run commandRunner, opts ...Option) *Renderer {
	t.Helper()
	if !platformSupported {
		t.Skip("Typst runner is unavailable on this platform")
	}
	defaults := []Option{WithBinaryPath("/usr/local/bin/typst"), WithFontPath("/opt/fonts"),
		WithTempDir(t.TempDir()), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))}
	r, err := newRenderer(t.Context(), run, append(defaults, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func withProbe(run commandRunner) commandRunner {
	return func(ctx context.Context, cmd command) ([]byte, error) {
		switch {
		case cmd.args[0] == "--version":
			return []byte("typst " + PinnedVersion), nil
		case slices.Equal(cmd.args, []string{"compile", "--help"}):
			return []byte("--ignore-embedded-fonts"), nil
		default:
			return run(ctx, cmd)
		}
	}
}

func fakeRender(cmd command) ([]byte, error) {
	if cmd.args[0] == "compile" {
		return nil, os.WriteFile(filepath.Join(cmd.dir, pdfFile), []byte("%PDF-test"), 0o600)
	}
	return []byte(validReport), nil
}

func requireMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != mode {
		t.Errorf("%s mode = %v, want %v", path, got, mode)
	}
}

func requireFile(t *testing.T, dir, name, want string) {
	t.Helper()
	path := filepath.Join(dir, name)
	requireMode(t, path, 0o600)
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Errorf("%s = %q, %v, want %q", path, data, err, want)
	}
}
