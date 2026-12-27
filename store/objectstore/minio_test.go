// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"testing"

	"github.com/altessa-s/go-atlas/store/objectstore"
)

func TestMinIO(t *testing.T) {
	t.Parallel()
	endpoint := os.Getenv("ATLAS_IT_S3_ENDPOINT")
	region := os.Getenv("ATLAS_IT_S3_REGION")
	access := os.Getenv("ATLAS_IT_S3_ACCESS_KEY")
	secret := os.Getenv("ATLAS_IT_S3_SECRET_KEY")
	bucket := os.Getenv("ATLAS_IT_S3_BUCKET")
	if endpoint == "" || region == "" || access == "" || secret == "" || bucket == "" {
		t.Skip("set ATLAS_IT_S3_ENDPOINT, ATLAS_IT_S3_REGION, ATLAS_IT_S3_ACCESS_KEY, ATLAS_IT_S3_SECRET_KEY and ATLAS_IT_S3_BUCKET")
	}
	c := newClient(t, localPolicy(t), endpoint,
		objectstore.WithRegion(region), objectstore.WithAccessKey(access), objectstore.WithSecretKey(secret), objectstore.WithBucket(bucket))
	if err := c.Head(t.Context()); err != nil {
		t.Fatal(err)
	}
	key := "covers/objectstore-test-" + rand.Text() + "+%.txt"
	t.Cleanup(func() {
		if err := c.Delete(context.WithoutCancel(t.Context()), key); err != nil {
			t.Error(err)
		}
	})
	const payload = "test data"
	if err := c.Put(t.Context(), key, []byte(payload), "text/plain"); err != nil {
		t.Fatal(err)
	}
	data, typ, err := c.Get(t.Context(), key, int64(len(payload)))
	if err != nil || string(data) != payload || typ != "text/plain" {
		t.Fatalf("Get = %q, %q, %v", data, typ, err)
	}
	if _, _, err := c.Get(t.Context(), key, 1); !errors.Is(err, objectstore.ErrTooLarge) {
		t.Errorf("bounded Get = %v", err)
	}
	for range 2 {
		if err := c.Delete(t.Context(), key); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := c.Get(t.Context(), key, 100); !errors.Is(err, objectstore.ErrNotFound) {
		t.Errorf("Get after deletion = %v", err)
	}
}
