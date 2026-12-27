// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize_test

import (
	"errors"
	"testing"

	"github.com/altessa-s/go-atlas/security/svgsanitize"
)

func TestViewBoxMinimum(t *testing.T) {
	t.Parallel()
	for _, box := range []string{
		"0 0 1e-300 1e-300",
		"0 0 5e-324 1",
		"0 0 1 5e-324",
		"0 0 0.0009 10",
		"0 0 10 1e-4",
	} {
		t.Run(box, func(t *testing.T) {
			t.Parallel()
			raw := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="` + box + `"><rect width="1" height="1"/></svg>`
			got, report, err := svgsanitize.Sanitize([]byte(raw), svgsanitize.Limits{})
			if !errors.Is(err, svgsanitize.ErrViewBox) || got != nil || report != (svgsanitize.Report{}) {
				t.Fatalf("Sanitize = %q, %+v, %v", got, report, err)
			}
		})
	}
}

func TestViewBoxFloorAndSmallCoordinates(t *testing.T) {
	t.Parallel()
	raw := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1e-3 0.001"><path d="M0 0 L1e-300 0"/></svg>`
	if _, _, err := svgsanitize.Sanitize([]byte(raw), svgsanitize.Limits{}); err != nil {
		t.Fatalf("Sanitize = %v", err)
	}
}
