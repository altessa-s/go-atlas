// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"errors"
	"testing"

	"github.com/altessa-s/go-atlas/store/objectstore"

	s3config "github.com/altessa-s/go-atlas/config/s3"
	corefactory "github.com/altessa-s/go-atlas/factory/core"
	factory "github.com/altessa-s/go-atlas/factory/store/objectstore"
)

func TestNew(t *testing.T) {
	t.Parallel()
	if _, err := factory.New(nil, nil); !errors.Is(err, corefactory.ErrConfigRequired) {
		t.Errorf("New(nil) = %v", err)
	}
	cfg := s3config.BucketConfig{Config: s3config.Default(), Bucket: "reports"}
	cfg.AccessKey, cfg.SecretKey, cfg.PathStyle = "test", "test", true
	if _, err := factory.New(&cfg, nil); err == nil {
		t.Error("New accepted a missing region")
	}
	cfg.Region = "us-east-1"
	if c, err := factory.New(&cfg, nil); err != nil || c == nil {
		t.Fatalf("New(valid) = %v", err)
	}
	cfg.Endpoint = "ftp://example.com"
	if _, err := factory.New(&cfg, nil); !errors.Is(err, objectstore.ErrInvalidRequest) {
		t.Errorf("New(FTP) = %v", err)
	}
}
