// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package svgsanitize filters UTF-8 SVG to a restricted set of drawing elements
// and produces a deterministic XML serialization.
//
// # Usage
//
//	clean, report, err := svgsanitize.Sanitize(src, svgsanitize.Limits{})
//
// Use [Verify] to check whether stored bytes already satisfy the same policy.
package svgsanitize
