// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/altessa-s/go-atlas/security/svgsanitize"
)

func TestCommentHyphens(t *testing.T) {
	t.Parallel()
	illegal := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><!-- a -- b --><rect width="1" height="1"/></svg>`
	got, report, err := svgsanitize.Sanitize([]byte(illegal), svgsanitize.Limits{})
	if !errors.Is(err, svgsanitize.ErrMalformed) || got != nil || report != (svgsanitize.Report{}) {
		t.Fatalf("double hyphen: Sanitize = %q, %+v, %v", got, report, err)
	}
	legal := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><!-- a - b --><rect width="1" height="1"/></svg>`
	got, _, err = svgsanitize.Sanitize([]byte(legal), svgsanitize.Limits{})
	if err != nil || strings.Contains(string(got), "<!--") || !strings.Contains(string(got), "<rect") {
		t.Fatalf("single hyphen: Sanitize = %q, %v", got, err)
	}
}
