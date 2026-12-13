// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

//go:build linux

package typst

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

func TestIntegrationNoNetwork(t *testing.T) {
	binary, fonts := integrationPaths(t)
	const traceWorker = "ATLAS_TYPST_TRACE_WORKER"
	if os.Getenv(traceWorker) == "1" {
		r := integrationRenderer(t, binary, fonts)
		input := Input{Template: []byte(`#let pkg = "@preview/" + "cetz:0.3.4"
#import pkg
`)}
		if _, err := r.Render(t.Context(), input); err != ErrCompile {
			t.Fatalf("package import error = %v, want %v", err, ErrCompile)
		}
		return
	}

	strace, err := exec.LookPath("strace")
	if err != nil {
		t.Fatal("strace is required for the Linux Typst network test")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tracePath := filepath.Join(t.TempDir(), "trace")
	// Trace the whole worker to preserve the renderer's validated helper invocation.
	cmd := exec.CommandContext(t.Context(), strace, "-ff", "-o", tracePath, "-e", "trace=open,openat,openat2,socket,connect",
		"-e", "inject=connect:error=ENETUNREACH", "--", self, "-test.run=^TestIntegrationNoNetwork$")
	cmd.Env = append(os.Environ(), traceWorker+"=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("traced test failed: %v\n%s", err, output)
	}
	traces, err := filepath.Glob(tracePath + ".*")
	if err != nil {
		t.Fatal(err)
	}
	network := regexp.MustCompile(`\bsocket\(AF_INET6?[, ]|\bconnect\(`)
	missingCert := regexp.MustCompile(`\bopen(?:at2?)?\([^\n]*"[^"\n]*/disabled-network\.pem"[^\n]*\)\s+= -1 ENOENT\b`)
	var reachedCert bool
	for _, path := range traces {
		trace, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if call := network.Find(trace); call != nil {
			t.Fatalf("dynamic import attempted network access: %s", call)
		}
		reachedCert = reachedCert || missingCert.Match(trace)
	}
	if !reachedCert {
		for _, path := range traces {
			trace, _ := os.ReadFile(path)
			t.Logf("TRACE %s (%d bytes):\n%s", filepath.Base(path), len(trace), trace[:min(len(trace), 3000)])
		}
		t.Fatal("dynamic import did not reach the missing TYPST_CERT file")
	}
}
