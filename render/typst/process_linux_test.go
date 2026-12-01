// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestLinuxHelperLimits(t *testing.T) {
	const cat = "/bin/cat"
	if _, err := os.Stat(cat); err != nil {
		t.Skip(err)
	}
	output, err := runCommand(t.Context(), command{
		path: cat, dir: t.TempDir(), args: []string{"/proc/self/limits"},
		memoryBytes: defaultMemoryBytes, fileBytes: defaultMaxPDFBytes + outputLimit,
	})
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
		"Max address space": "1073741824 1073741824 bytes",
		"Max file size":     "3211264 3211264 bytes",
	} {
		if got := limits[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}
