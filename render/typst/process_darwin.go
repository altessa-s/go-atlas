// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

const useHelper = false

func childCommand(spec command) (string, []string, error) { return spec.path, spec.args, nil }

// RunHelper is a no-op on macOS.
func RunHelper() {}
