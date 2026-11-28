// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package updatevalidation_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-aip/fieldmask/update"

	"github.com/altessa-s/go-atlas/internal/transport/updatevalidation"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func BenchmarkResolveOmittedMask(b *testing.B) {
	for _, tc := range []struct {
		name  string
		value float64
	}{
		{name: "nonzero", value: 2},
		{name: "negative-zero", value: math.Copysign(0, -1)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			msg := wrapperspb.Double(tc.value)
			spec, err := update.NewSpec(msg)
			require.NoError(b, err)
			for b.Loop() {
				_, err := updatevalidation.ResolveMask(spec, msg, nil)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
