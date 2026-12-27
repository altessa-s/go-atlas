// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	useHelper         = true
	helperFailureExit = 125
	prSetNoNewPrivs   = 38 // Linux UAPI PR_SET_NO_NEW_PRIVS, missing from syscall on some architectures.
)

func childCommand(spec command) (string, []string, error) {
	self, err := os.Executable()
	args := make([]string, 0, 3+len(spec.args))
	args = append(args, spec.path, strconv.FormatUint(spec.memoryBytes, 10), strconv.FormatUint(spec.fileBytes, 10))
	return self, append(args, spec.args...), err
}

// RunHelper handles the renderer's Linux re-exec. Call it first in main.
// In helper mode it replaces the process with Typst or exits if setup fails.
// Applications using RunHelper must not be setuid, setgid, or file-capability
// executables, or be invoked through a sudo rule that permits SETENV.
func RunHelper() {
	if os.Getenv(helperEnv) != helperValue {
		return
	}
	runHelper()
	os.Exit(helperFailureExit)
}

func runHelper() {
	if len(os.Args) < 5 || !filepath.IsAbs(os.Args[1]) || !helperParent() {
		return
	}
	path, args := os.Args[1], os.Args[4:]
	dir, epoch := os.Getenv("HOME"), os.Getenv("SOURCE_DATE_EPOCH")
	memory, memoryErr := strconv.ParseUint(os.Args[2], 10, 64)
	fileSize, sizeErr := strconv.ParseUint(os.Args[3], 10, 64)
	if memoryErr != nil || sizeErr != nil || !helperDirectory(dir) || !validHelperArgs(dir, epoch, args, memory, fileSize) {
		return
	}

	// Exec must not allocate once the address-space limit is set: the Go runtime of
	// this process then cannot map new memory and dies with "fatal error: out of
	// memory" before Typst starts. Everything Exec would build is prepared first,
	// the collector is stopped so that no background work needs new spans, and the
	// final step is a raw execve.
	pathPtr, err := syscall.BytePtrFromString(path)
	if err != nil {
		return
	}
	argvPtr, err := syscall.SlicePtrFromStrings(append([]string{path}, args...))
	if err != nil {
		return
	}
	envPtr, err := syscall.SlicePtrFromStrings(childEnvironment(dir, epoch))
	if err != nil {
		return
	}
	debug.SetGCPercent(-1)

	// no_new_privs is per thread. Exec must use the thread that set it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0)
	if errno != 0 || !setLimit(syscall.RLIMIT_CORE, 0) ||
		(memory != 0 && !setLimit(syscall.RLIMIT_AS, memory)) ||
		(fileSize != 0 && !setLimit(syscall.RLIMIT_FSIZE, fileSize)) {
		return
	}
	// #nosec G103 -- the pointers come from the conversions above and stay alive until execve replaces the process.
	//nolint:gosec // Only a validated re-exec reaches this call.
	_, _, errno = syscall.RawSyscall(syscall.SYS_EXECVE,
		uintptr(unsafe.Pointer(pathPtr)), uintptr(unsafe.Pointer(&argvPtr[0])), uintptr(unsafe.Pointer(&envPtr[0])))
	// execve returns only when it failed; the caller then exits with helperFailureExit.
	runtime.KeepAlive(pathPtr)
	runtime.KeepAlive(argvPtr)
	runtime.KeepAlive(envPtr)

	if errno != 0 {
		return
	}
}

func helperParent() bool {
	if os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return false
	}
	const selfPath = "/proc/self/exe"
	self, err := os.Stat(selfPath)
	if err != nil || self.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return false
	}
	if _, xattrErr := syscall.Getxattr(selfPath, "security.capability", nil); xattrErr != syscall.ENODATA && xattrErr != syscall.ENOTSUP {
		return false
	}
	parent, err := os.Stat("/proc/" + strconv.Itoa(os.Getppid()) + "/exe")
	return err == nil && os.SameFile(self, parent)
}

func helperDirectory(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	cwd, err := os.Stat(".")
	if err != nil {
		return false
	}
	info, err := os.Stat(dir)
	return err == nil && os.SameFile(cwd, info)
}

func validHelperArgs(dir, epoch string, args []string, memory, fileSize uint64) bool {
	if slices.Equal(args, []string{"--version"}) || slices.Equal(args, []string{compileCommand, "--help"}) ||
		slices.Equal(args, []string{"info", "--format", "json"}) {
		return true
	}
	const fontArg = 4
	if len(args) <= fontArg || memory == 0 || fileSize == 0 {
		return false
	}
	fonts := args[fontArg]
	if !filepath.IsAbs(fonts) || strings.ContainsRune(fonts, filepath.ListSeparator) {
		return false
	}
	timestamp, err := strconv.ParseInt(epoch, 10, 64)
	if err != nil || timestamp < 0 {
		return false
	}
	lastArg := reportSelector
	switch args[0] {
	case compileCommand:
		lastArg = filepath.Join(dir, pdfFile)
	case "query":
	default:
		return false
	}
	embeddedFontFlag := slices.Contains(args, "--ignore-embedded-fonts")
	return slices.Equal(args, renderArgs(dir, fonts, epoch, args[0], lastArg, embeddedFontFlag))
}

func setLimit(resource int, n uint64) bool {
	var limit syscall.Rlimit
	if syscall.Getrlimit(resource, &limit) != nil {
		return false
	}
	limit.Max = min(limit.Max, n)
	limit.Cur = min(limit.Cur, limit.Max)
	return syscall.Setrlimit(resource, &limit) == nil
}
