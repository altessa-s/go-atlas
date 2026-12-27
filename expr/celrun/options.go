// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

//go:generate go tool optgen generate

const (
	// DefaultCostLimit is the maximum runtime cost per evaluation.
	DefaultCostLimit uint64 = 100_000
	// DefaultInputLimit is the aggregate input size in bytes and collection entries.
	DefaultInputLimit uint64 = 65_536
	// DefaultInterruptCheckFrequency is the number of comprehension iterations between context checks.
	DefaultInterruptCheckFrequency uint = 100
)

type options struct {
	// inputLimit bounds the aggregate size of activation values before evaluation.
	inputLimit uint64 `optcheck:"min=1" optgen:"default=DefaultInputLimit,onfail=skip"`
	// costLimit bounds the runtime cost of a single evaluation.
	costLimit uint64 `optcheck:"min=1" optgen:"default=DefaultCostLimit,onfail=skip"`
	// interruptCheckFrequency controls how often comprehensions check the evaluation context.
	interruptCheckFrequency uint `optcheck:"min=1" optgen:"default=DefaultInterruptCheckFrequency,onfail=skip"`
}
