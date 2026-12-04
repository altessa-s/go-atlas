// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxHelperLimits(t *testing.T) {
	spec := fixtureSpec(t, t.TempDir(), "linux limits")
	spec.memoryBytes = 1 << 47 // The race runtime reserves a large virtual address range.
	spec.fileBytes = defaultMaxPDFBytes + outputLimit
	output, err := runCommand(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	// /proc/self/limits reports the limits observed by the executable after exec.
	limits := make(map[string]string)
	for line := range bytes.Lines(output) {
		fields := strings.Fields(string(line))
		if len(fields) >= 4 {
			limits[strings.Join(fields[:len(fields)-3], " ")] = strings.Join(fields[len(fields)-3:], " ")
		}
	}
	for name, want := range map[string]string{
		"Max address space":  "140737488355328 140737488355328 bytes",
		"Max file size":      "3211264 3211264 bytes",
		"Max core file size": "0 0 bytes",
	} {
		if got := limits[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !bytes.Contains(output, []byte("NoNewPrivs:\t1\n")) {
		t.Error("no_new_privs was not enabled in the child")
	}
}

func TestLinuxHelperArguments(t *testing.T) {
	dir := "/tmp/atlas-render"
	for _, tc := range []struct {
		name       string
		args       []string
		mem, files uint64
		want       bool
	}{
		{"version probe", []string{"--version"}, 0, 0, true},
		{"help probe", []string{"compile", "--help"}, 0, 0, true},
		{"info probe", []string{"info", "--format", "json"}, 0, 0, true},
		{"compile", renderArgs(dir, "/fonts", "0", "compile", filepath.Join(dir, pdfFile), false), 1, 1, true},
		{"query", renderArgs(dir, "/fonts", "0", "query", reportSelector, true), 1, 1, true},
		{"compile without memory limit", renderArgs(dir, "/fonts", "0", "compile", filepath.Join(dir, pdfFile), true), 0, 1, false},
		{"query without file limit", renderArgs(dir, "/fonts", "0", "query", reportSelector, false), 1, 0, false},
		{"unknown flag", []string{"compile", "--unknown"}, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validHelperArgs(dir, "0", tc.args, tc.mem, tc.files); got != tc.want {
				t.Errorf("validHelperArgs() = %t, want %t", got, tc.want)
			}
		})
	}
}
