// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

//go:build linux

package typst

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

func TestIntegrationNoNetwork(t *testing.T) {
	binary, fonts := integrationPaths(t)
	strace, err := exec.LookPath("strace")
	if err != nil {
		t.Fatal("strace is required for the Linux Typst network test")
	}
	r := integrationRenderer(t, binary, fonts)
	tracePath := filepath.Join(t.TempDir(), "trace")
	var certPath string
	r.run = func(ctx context.Context, cmd command) ([]byte, error) {
		certPath = filepath.Join(cmd.dir, "disabled-network.pem")
		// Follow worker threads and intercept connections so a regression still runs offline.
		cmd.args = append([]string{"-ff", "-o", tracePath, "-e", "trace=open,openat,openat2,socket,connect",
			"-e", "inject=connect:error=ENETUNREACH", "--", cmd.path}, cmd.args...)
		cmd.path = strace
		return runCommand(ctx, cmd)
	}
	input := Input{Template: []byte(`#let pkg = "@preview/" + "cetz:0.3.4"
#import pkg
`)}
	if _, err := r.Render(t.Context(), input); err != ErrCompile {
		t.Fatalf("package import error = %v, want %v", err, ErrCompile)
	}
	traces, err := filepath.Glob(tracePath + ".*")
	if err != nil {
		t.Fatal(err)
	}
	network := regexp.MustCompile(`\bsocket\(AF_INET6?[, ]|\bconnect\(`)
	missingCert := regexp.MustCompile(`\bopen(?:at2?)?\([^\n]*"` + regexp.QuoteMeta(certPath) + `"[^\n]*\)\s+= -1 ENOENT\b`)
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
		t.Fatal("dynamic import did not reach the missing TYPST_CERT file")
	}
}
