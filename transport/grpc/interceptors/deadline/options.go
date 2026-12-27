// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package deadline

//go:generate go tool optgen generate --type=options

import (
	"log/slog"
	"regexp"
	"time"
)

// options holds the configuration of the deadline interceptor.
type options struct {
	// WithLimit sets the longest time a call may run. A call without a deadline, or with a later one, runs with a
	// deadline this long after it arrives instead of being refused. Zero, the default, refuses a call without a
	// deadline and leaves the deadline of every other call as the client set it.
	limit time.Duration `optcheck:"min=0"`
	// WithLogger sets the logger of the interceptor.
	logger *slog.Logger `optgen:"default=slog.New(slog.DiscardHandler)"`
	// ignoreMethods and ignorePatterns exempt methods besides the gRPC health and reflection services, which are
	// always exempt.
	ignoreMethods  []string
	ignorePatterns []*regexp.Regexp
}
