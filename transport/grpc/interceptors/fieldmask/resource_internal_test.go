// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package fieldmask

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadResource_DoesNotCacheMissingDescriptor(t *testing.T) {
	t.Parallel()
	const method = "/unregistered.v1.Service/GetResource"
	i := &interceptor{}
	require.Nil(t, i.readResource(method))
	_, cached := i.resources.Load(method)
	require.False(t, cached, "a missing descriptor should not leave a cache entry")
}
