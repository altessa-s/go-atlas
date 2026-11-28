// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package fieldmask

import (
	"context"
	"strings"

	"github.com/altessa-s/go-aip/fieldmask/extract"

	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// DefaultMetadataReadMaskHeader is the gRPC metadata key
// [MetadataReadExtractor] reads by default. It matches the Google Cloud
// convention for transporting an AIP-157 read mask through a side channel
// (HTTP query parameter "$fields" maps to this header on the wire).
const DefaultMetadataReadMaskHeader = "x-goog-fieldmask"

// MetadataReadExtractor builds a [extract.ReadFunc] that reads
// the field mask from incoming gRPC metadata per AIP-157.
//
// The header value is a comma-separated list of paths in the JSON wire
// format of [google.protobuf.FieldMask]. Per AIP-157, an explicit "*" — or a
// missing header — means "all fields"; the extractor surfaces those as
// ok=false so the interceptor performs a silent passthrough without
// filtering. Surrounding whitespace around paths is trimmed; empty entries
// are dropped. When the metadata key carries multiple values, only the
// first is consulted.
//
// The default header name is [DefaultMetadataReadMaskHeader]; override it
// with [WithMetadataHeader]. gRPC normalizes metadata keys to lower-case on
// the wire, so the lookup is effectively case-insensitive.
func MetadataReadExtractor(opts ...MetadataExtractorOption) extract.ReadFunc {
	cfg := defaultMetadataExtractorOptions()
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	return metadataReadExtractor(cfg.metadataHeader, false)
}

func metadataReadExtractor(header string, includeWildcard bool) extract.ReadFunc {
	return func(ctx context.Context, _ proto.Message) (*fieldmaskpb.FieldMask, bool) {
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return nil, false
		}

		values := md.Get(header)
		if len(values) == 0 {
			return nil, false
		}

		raw := strings.TrimSpace(values[0])
		if raw == "" || (raw == "*" && !includeWildcard) {
			return nil, false
		}

		paths := parseMetadataMaskHeader(raw)
		if len(paths) == 0 {
			return nil, false
		}

		return &fieldmaskpb.FieldMask{Paths: paths}, true
	}
}

// parseMetadataMaskHeader splits a comma-separated mask header value into
// its individual paths. Surrounding whitespace is trimmed and empty
// segments are dropped.
func parseMetadataMaskHeader(raw string) []string {
	var paths []string
	for p := range strings.SplitSeq(raw, ",") {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			paths = append(paths, trimmed)
		}
	}
	return paths
}
