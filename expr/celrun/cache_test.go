// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import "testing"

func TestEnvironmentCache(t *testing.T) {
	t.Parallel()
	runner, err := New()
	if err != nil {
		t.Fatal(err)
	}
	variables := []Variable{{Name: "x", Type: "int"}}
	limits := Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	first, err := runner.environment(variables, limits)
	if err != nil {
		t.Fatal(err)
	}
	again, err := runner.environment(variables, limits)
	if err != nil || first != again {
		t.Fatalf("repeated declaration and limits reused environment = %t, error %v", first == again, err)
	}
	different, err := runner.environment([]Variable{{Name: "x", Type: "string"}}, limits)
	if err != nil || first == different {
		t.Fatalf("different declaration reused environment = %t, error %v", first == different, err)
	}
	limits.MaxRecursion--
	different, err = runner.environment(variables, limits)
	if err != nil || first == different {
		t.Fatalf("different recursion limit reused environment = %t, error %v", first == different, err)
	}
}
