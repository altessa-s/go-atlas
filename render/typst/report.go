// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import "encoding/json/v2"

func parseReport(output []byte, maxPages int) (Result, error) {
	var elements []struct {
		Func  string    `json:"func"`
		Label string    `json:"label"`
		Value BlockPage `json:"value"`
	}
	if err := json.Unmarshal(output, &elements); err != nil {
		return Result{}, ErrCompile
	}
	var result Result
	ids := make(map[string]bool)
	for _, element := range elements {
		if element.Func != "metadata" || element.Value.Page < 1 || result.PageCount != 0 {
			return Result{}, ErrCompile
		}
		switch element.Label {
		case "<atlas-block>":
			if element.Value.ID == "" || ids[element.Value.ID] {
				return Result{}, ErrCompile
			}
			ids[element.Value.ID] = true
			result.Blocks = append(result.Blocks, element.Value)
		case "<atlas-end>":
			result.PageCount = element.Value.Page
		default:
			return Result{}, ErrCompile
		}
	}
	if result.PageCount == 0 {
		return Result{}, ErrCompile
	}
	for _, block := range result.Blocks {
		if block.Page > result.PageCount {
			return Result{}, ErrCompile
		}
	}
	if result.PageCount > maxPages {
		return Result{}, ErrTooManyPages
	}
	return result, nil
}
