// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const (
	useHelper         = true
	helperFailureExit = 125
)

func childCommand(spec command) (string, []string, error) {
	self, err := os.Executable()
	args := make([]string, 0, 3+len(spec.args))
	args = append(args, spec.path, strconv.FormatUint(spec.memoryBytes, 10), strconv.FormatUint(spec.fileBytes, 10))
	return self, append(args, spec.args...), err
}

// RunHelper handles the renderer's Linux re-exec. Call it first in main.
// In helper mode it replaces the process with Typst or exits if setup fails.
func RunHelper() {
	if os.Getenv(helperEnv) != helperValue {
		return
	}
	if len(os.Args) >= 5 && filepath.IsAbs(os.Args[1]) {
		path := os.Args[1]
		args := append([]string{path}, os.Args[4:]...)
		env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, helperEnv+"=") })
		if setLimit(syscall.RLIMIT_AS, os.Args[2]) && setLimit(syscall.RLIMIT_FSIZE, os.Args[3]) {
			// #nosec G204 -- only invoked with the configured binary and internal command arguments.
			_ = syscall.Exec(path, args, env)
		}
	}
	os.Exit(helperFailureExit)
}

func setLimit(resource int, value string) bool {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return false
	}
	if n == 0 {
		return true
	}
	var limit syscall.Rlimit
	if syscall.Getrlimit(resource, &limit) != nil {
		return false
	}
	limit.Max = min(limit.Max, n)
	limit.Cur = min(limit.Cur, limit.Max)
	return syscall.Setrlimit(resource, &limit) == nil
}
