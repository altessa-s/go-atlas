// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

//go:build !linux && !darwin

package typst

import "context"

const (
	platformSupported = false
	pdfOpenFlags      = 0
)

func runCommand(context.Context, command) ([]byte, error) { return nil, ErrUnavailable }

// RunHelper is a no-op on unsupported platforms.
func RunHelper() {}
