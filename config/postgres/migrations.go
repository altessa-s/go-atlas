// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgresconfig

import (
	"errors"
	"math"
	"time"

	"github.com/altessa-s/go-atlas-core/types/redacted"

	validationconfig "github.com/altessa-s/go-nomos/validation"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Migrations configures schema migrations run over their own direct session, apart from the application pools.
type Migrations struct {
	// DSN points directly at PostgreSQL, not at a transaction pooler. Only a migration run requires it.
	DSN redacted.RedactedString `yaml:"dsn"`
	// LockTimeout bounds each lock wait inside a migration. Zero selects the default within the primary migration budget.
	LockTimeout time.Duration `yaml:"lockTimeout"`
}

const defaultMigrationLock = 5 * time.Second

// DefaultMigrations returns the default migration settings. Supply DSN before migrating.
func DefaultMigrations() Migrations { return Migrations{} }

// Validate checks the optional DSN and the PostgreSQL range of an explicitly set lock timeout.
func (m Migrations) Validate() error {
	if !m.DSN.IsEmpty() && !validDSN(m.DSN) {
		return errors.New("invalid PostgreSQL migration DSN")
	}
	return validationconfig.ValidateStruct(&m, validation.Field(&m.LockTimeout,
		validation.Min(time.Millisecond), validation.Max(maxServerTimeout)))
}

// ValidateWith also checks the inherited TLS settings and the primary migration budget.
func (m Migrations) ValidateWith(primary Config) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if !m.DSN.IsEmpty() {
		if err := validateTLS(m.DSN, primary.TLS); err != nil {
			return err
		}
	}
	if m.DSN.IsEmpty() && m.LockTimeout == 0 {
		return nil
	}
	m.LockTimeout = m.EffectiveLockTimeout(primary)
	return validationconfig.ValidateStruct(&m, validation.Field(&m.LockTimeout,
		validation.Required, validation.Min(time.Millisecond), validation.Max(primary.MigrationTimeout)))
}

// EffectiveLockTimeout returns the explicit lock timeout or the default of 5 seconds capped by primary.MigrationTimeout.
// Call ValidateWith before using the result to run migrations.
func (m Migrations) EffectiveLockTimeout(primary Config) time.Duration {
	if m.LockTimeout != 0 {
		return m.LockTimeout
	}
	return min(defaultMigrationLock, primary.MigrationTimeout)
}

// MigrationSession returns the settings of the single direct session a migration run uses: the primary settings,
// including TLS, with m.DSN, direct pooling, one connection and no reserved pools. The session's statement and lock timeouts
// follow MigrationTimeout up to PostgreSQL's maximum. Configure the runner's acquisition budget and per-step lock timeout separately.
func (c Config) MigrationSession(m Migrations) Config {
	c.DSN = m.DSN
	c.Pooling = direct
	c.Pools = nil
	c.MaxOpenConnections = 1
	c.MaxIdleConnections = 1
	c.StatementTimeout = min(c.MigrationTimeout, maxServerTimeout)
	c.LockTimeout = c.StatementTimeout
	return c
}

const maxServerTimeout = math.MaxInt32 * time.Millisecond
