// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

//go:build linux || darwin

package typst

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const processFixture = "atlas-typst-process-fixture"
const fixtureFileSize = 1024

func TestMain(m *testing.M) {
	RunHelper()
	if len(os.Args) == 3 && os.Args[1] == processFixture {
		os.Exit(runFixture(os.Args[2]))
	}
	if action, err := os.ReadFile(processFixture); err == nil {
		os.Exit(runFixture(string(action)))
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
	case "environment":
		_, _ = fmt.Fprintln(os.Stdout, strings.Join(os.Environ(), "\n"))
	case "linux limits":
		for _, path := range []string{"/proc/self/limits", "/proc/self/status"} {
			data, err := os.ReadFile(path)
			if err != nil {
				return 2
			}
			_, _ = os.Stdout.Write(data)
		}
	case "file size limit":
		return runFileSizeFixture()
	case "diagnostic", "diagnostic flooded", "diagnostic successful", "diagnostic mid-line", "warning", "diagnostic killed":
		_, _ = fmt.Fprintln(os.Stderr, "warning: unknown font family: MissingFont")
		if action == "diagnostic flooded" {
			_, _ = fmt.Fprintln(os.Stderr, strings.Repeat("x", outputLimit+1))
		}
		if action == "diagnostic mid-line" {
			_, _ = fmt.Fprint(os.Stderr, "warning: ")
		}
		if action != "warning" {
			_, _ = fmt.Fprint(os.Stderr, fileSizeDiagnostic)
		}
		if action == "diagnostic killed" {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
		if action != "diagnostic successful" {
			return 1
		}
	}
	return 0
}

func runFileSizeFixture() int {
	if !useHelper {
		// On macOS the fixture applies the limit itself to exercise the kernel error.
		limit := syscall.Rlimit{Cur: fixtureFileSize, Max: fixtureFileSize}
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			return 2
		}
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGXFSZ)
	defer signal.Stop(signals)
	_, _ = fmt.Fprintln(os.Stderr, "warning: unknown font family: MissingFont")
	if err := os.WriteFile("fixture-output", make([]byte, 2*fixtureFileSize), 0o600); !errors.Is(err, syscall.EFBIG) {
		return 2
	}
	select {
	case <-signals:
	case <-time.After(time.Second):
		return 2
	}
	_, _ = fmt.Fprint(os.Stderr, fileSizeDiagnostic)
	return 1
}

func fixtureSpec(t *testing.T, dir, action string) command {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, processFixture), []byte(action), 0o600); err != nil {
		t.Fatal(err)
	}
	return command{path: self, dir: dir, args: []string{"--version"}}
}

func TestProcessEnvironment(t *testing.T) {
	for _, key := range []string{"ATLAS_FIXTURE_SECRET", "HTTPS_PROXY", "TYPST_FONT_PATHS", helperEnv} {
		t.Setenv(key, "parent-value")
	}
	t.Setenv(helperEnv, helperValue)
	dir := t.TempDir()
	spec := fixtureSpec(t, dir, "environment")
	spec.epoch = "123"
	out, err := runCommand(t.Context(), spec)
	want := []string{"HOME=" + dir, "SOURCE_DATE_EPOCH=123", "TYPST_CERT=" + filepath.Join(dir, "disabled-network.pem")}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	slices.Sort(got)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("child environment had %d entries, want only the three dedicated variables (process error: %v)", len(got), err)
	}
}

func TestKernelFileSizeDiagnostic(t *testing.T) {
	dir := t.TempDir()
	spec := fixtureSpec(t, dir, "file size limit")
	spec.epoch = "0"
	spec.memoryBytes = 1 << 47
	spec.fileBytes = fixtureFileSize
	spec.args = renderArgs(dir, "/fonts", spec.epoch, "compile", filepath.Join(dir, pdfFile), true)
	_, err := runCommand(t.Context(), spec)
	if !errors.Is(err, errFileSize) {
		t.Errorf("runCommand() error = %v, want file-size error", err)
	}
	info, err := os.Stat(filepath.Join(dir, "fixture-output"))
	if err != nil || info.Size() != fixtureFileSize {
		t.Errorf("limited file = %v, %v, want exactly %d bytes", info, err, fixtureFileSize)
	}
}

func TestProcessFileSizeDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		fixture, verb string
		want          error
	}{
		{"diagnostic", "compile", ErrTooLarge},
		{"diagnostic flooded", "compile", ErrTooLarge},
		{"diagnostic mid-line", "compile", ErrCompile},
		{"warning", "compile", ErrCompile},
		{"diagnostic killed", "compile", ErrCompile},
		{"diagnostic successful", "compile", nil},
		{"diagnostic", "query", ErrCompile},
	} {
		t.Run(tc.fixture+"/"+tc.verb, func(t *testing.T) {
			r := testRenderer(t, withProbe(func(ctx context.Context, cmd command) ([]byte, error) {
				if cmd.args[0] != tc.verb {
					return fakeRender(cmd)
				}
				cmd.path = fixtureSpec(t, cmd.dir, tc.fixture).path
				cmd.memoryBytes = 1 << 47 // The race runtime reserves a large virtual address range.
				if tc.fixture == "diagnostic successful" {
					if _, err := fakeRender(cmd); err != nil {
						return nil, err
					}
				}
				return runCommand(ctx, cmd)
			}))
			if _, err := r.Render(t.Context(), Input{}); err != tc.want {
				t.Errorf("Render() error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestProcessGroupCancellation(t *testing.T) {
	dir := t.TempDir()
	spec := fixtureSpec(t, dir, "parent")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runCommand(ctx, spec)
		done <- err
	}()

	waitFor(t, "descendant to acquire its lock", func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled command error = %v, want context.Canceled", err)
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
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	output, err := runCommand(ctx, fixtureSpec(t, t.TempDir(), "output"))
	failure, ok := errors.AsType[*processError](err)
	// Coverage-instrumented fixture processes can emit an extra stderr diagnostic.
	if len(output) != 0 || !ok || failure.stderrBytes < outputLimit+1 || failure.exitCode != 0 {
		t.Errorf("oversize command output returned %d bytes, failure %+v", len(output), failure)
	}
}

func TestRenderCleanupFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("filesystem permissions cannot force cleanup failure as root")
	}
	for _, tc := range []struct {
		name     string
		maxPages int
		want     error
	}{
		{"after success", 3, ErrCompile},
		{"after page limit", 2, ErrTooManyPages},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRenderer(t, withProbe(func(_ context.Context, cmd command) ([]byte, error) {
				if cmd.args[0] == "query" {
					blockCleanup(t, cmd.dir)
				}
				return fakeRender(cmd)
			}), WithMaxPages(tc.maxPages))
			result, err := r.Render(t.Context(), Input{})
			if err != tc.want || len(result.PDF) != 0 {
				t.Errorf("Render() returned %d bytes, error %v, want no PDF and %v", len(result.PDF), err, tc.want)
			}
		})
	}

	t.Run("startup", func(t *testing.T) {
		r, err := newRenderer(t.Context(), func(_ context.Context, cmd command) ([]byte, error) {
			blockCleanup(t, cmd.dir)
			return nil, os.ErrNotExist
		}, WithBinaryPath("/usr/local/bin/typst"), WithFontPath("/opt/fonts"), WithTempDir(t.TempDir()))
		if r != nil || err != ErrCompile {
			t.Errorf("New() = %v, %v, want cleanup error", r, err)
		}
	})
}

func blockCleanup(t *testing.T, dir string) {
	t.Helper()
	blocked := filepath.Join(dir, "read-only")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(blocked, 0o700); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(blocked, 0o500); err != nil {
		t.Fatal(err)
	}
}

func TestRenderRequiresRegularPDF(t *testing.T) {
	for _, stage := range []string{"compile", "query"} {
		t.Run(stage, func(t *testing.T) {
			r := testRenderer(t, withProbe(func(_ context.Context, cmd command) ([]byte, error) {
				out, err := fakeRender(cmd)
				if err != nil || cmd.args[0] != stage {
					return out, err
				}
				path := filepath.Join(cmd.dir, pdfFile)
				if err := os.Rename(path, filepath.Join(cmd.dir, "regular.pdf")); err != nil {
					return nil, err
				}
				return out, os.Symlink("regular.pdf", path)
			}))
			if result, err := r.Render(t.Context(), Input{}); err != ErrCompile || len(result.PDF) != 0 {
				t.Errorf("Render() returned %d bytes, error %v, want no PDF and %v", len(result.PDF), err, ErrCompile)
			}
		})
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

func FuzzProcessStderr(f *testing.F) {
	f.Add([]byte(fileSizeDiagnostic), uint16(1))
	f.Add([]byte("warning: unknown font family\n"+fileSizeDiagnostic), uint16(32))
	f.Add([]byte(strings.Repeat("x", outputLimit+1)+"\n"+fileSizeDiagnostic), uint16(16384))
	f.Add([]byte("warning: "+fileSizeDiagnostic), uint16(2))
	f.Fuzz(func(t *testing.T, data []byte, chunk uint16) {
		var stderr processStderr
		step := int(chunk) + 1
		for start := 0; start < len(data); start += step {
			part := data[start:min(start+step, len(data))]
			if n, err := stderr.Write(part); n != len(part) || err != nil {
				t.Fatalf("Write() = %d, %v, want %d bytes consumed", n, err, len(part))
			}
		}
		want := false
		for line := range bytes.Lines(data) {
			want = want || string(line) == fileSizeDiagnostic
		}
		if stderr.fileSize != want || stderr.count != int64(len(data)) {
			t.Errorf("tracked file-size diagnostic = %t and %d bytes, want %t and %d bytes", stderr.fileSize, stderr.count, want, len(data))
		}
	})
}
