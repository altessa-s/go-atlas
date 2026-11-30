// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package updatevalidation

import (
	"github.com/altessa-s/go-aip/fieldmask/update"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// ResolveMask resolves a request mask against the registered update spec.
func ResolveMask(spec *update.Spec, resource proto.Message, raw *fieldmaskpb.FieldMask) (update.ResolvedMask, error) {
	return spec.ResolveMask(resource, raw)
}
