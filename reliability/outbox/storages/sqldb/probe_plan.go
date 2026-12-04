// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/altessa-s/go-atlas/reliability/outbox"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

const (
	explainProbe       = "EXPLAIN (VERBOSE, FORMAT JSON) "
	claimProbeBudget   = time.Second
	claimProbeInterval = time.Minute
)

var (
	errProbeScan    = errors.New("outbox predecessor probe has no ordered index scan bounded by key prefix and sequence")
	errProbeUnknown = errors.New("could not independently verify the nearest-predecessor access path")
)

func (s *Store) checkProbeForClaim(ctx context.Context) error {
	if ctx.Err() != nil || s.probeChecked.Load() || s.probeCoolingDown() {
		return nil
	}
	err := s.checkPredecessorPlan(ctx, true)
	switch {
	case errors.Is(err, errProbeScan):
		return err
	case err != nil && ctx.Err() == nil && s.probeErrorLogged.CompareAndSwap(false, true):
		s.logger.ErrorContext(ctx, "could not explain outbox predecessor probe", "table", s.table, "error", err.Error())
	}
	return nil
}

func (s *Store) probeCoolingDown() bool {
	retryAt := s.probeRetryAt.Load()
	return retryAt != nil && time.Now().Before(*retryAt)
}

func (s *Store) checkPredecessorPlan(callerCtx context.Context, claim bool) error {
	if s.probeChecked.Load() {
		return nil
	}
	ctx := callerCtx
	if claim {
		// Reserve part of the claim's deadline for dispatch. Schema setup
		// uses its caller's context directly.
		budget := claimProbeBudget
		if deadline, ok := callerCtx.Deadline(); ok {
			budget = min(budget, time.Until(deadline)/2) //nolint:mnd // Reserve half the remaining deadline for dispatch.
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(callerCtx, budget)
		defer cancel()
	}
	select {
	case s.probeCheck <- struct{}{}:
		defer func() { <-s.probeCheck }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.probeChecked.Load() || (claim && s.probeCoolingDown()) {
		return nil
	}

	err := s.explainPredecessorPlan(ctx)
	if err == nil || errors.Is(err, errProbeUnknown) {
		if err != nil {
			s.logger.WarnContext(ctx, "outbox predecessor index verification inconclusive", "table", s.table, "reason", err.Error())
		}
		s.probeChecked.Store(true)
		return nil
	}
	if claim && callerCtx.Err() == nil && !errors.Is(err, errProbeScan) {
		// Set the retry time before releasing the check to waiting claims.
		s.probeRetryAt.Store(new(time.Now().Add(claimProbeInterval)))
	}
	return err
}

func (s *Store) explainPredecessorPlan(ctx context.Context) error {
	var raw []byte
	err := s.db.ReadOnlyTx(ctx, func(tx *sql.Tx) error {
		// Prefer an ordered index path even when an unrelated index
		// followed by a sort would otherwise have a lower estimated cost.
		for _, setting := range [...]string{"enable_seqscan", "enable_bitmapscan", "enable_tidscan", "enable_sort"} {
			if _, err := tx.ExecContext(ctx, "SET LOCAL "+setting+" = off"); err != nil {
				return err
			}
		}
		// Explain the production statement with the predecessor still
		// correlated to a candidate. VERBOSE qualifies columns by their alias.
		// EXPLAIN without ANALYZE takes no row locks.
		return tx.QueryRowContext(ctx, explainProbe+s.stmts.fetchPending, string(outbox.StatusPending), int64(1)).Scan(&raw)
	})
	if err != nil {
		return coreerrs.WrapOperation(err, "explain outbox predecessor probe")
	}

	var result []struct{ Plan probePlanNode }
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("decode outbox predecessor plan: %w", err)
	}
	if len(result) != 1 {
		return errors.New("expected one plan for the outbox predecessor probe")
	}
	_, access := result[0].Plan.predecessorAccess(s.stmts.predecessorAlias)
	if access == probeUnrelated || access == probeInconclusive {
		return errProbeUnknown
	}
	if access == probeUnusable {
		return fmt.Errorf("%w: %w on %s. Rebuild any invalid index left by a failed CREATE INDEX CONCURRENTLY, or create an index with: "+
			"CREATE INDEX ON %s (%s, seq) WHERE status IN %s",
			coreerrs.ErrFailedPrecondition, errProbeScan, s.table, s.table, postgresOrderPrefix, undeliveredStatuses)
	}
	return nil
}

type probePlanNode struct {
	NodeType     string          `json:"Node Type"`
	Relationship string          `json:"Parent Relationship"`
	SubplanName  string          `json:"Subplan Name"`
	Relation     string          `json:"Relation Name"`
	Alias        string          `json:"Alias"`
	IndexCond    string          `json:"Index Cond"`
	Plans        []probePlanNode `json:"Plans"`
}

type probeAccess uint8

const (
	probeUnrelated probeAccess = iota
	probeUsable
	probeUnusable
	probeInconclusive
)

func (p *probePlanNode) predecessorAccess(alias string) (name string, access probeAccess) {
	switch p.Relationship {
	case "InitPlan":
		return "", probeUnrelated
	case "SubPlan":
		if p.NodeType == "Limit" {
			if branchAccess, extra := p.probeAccess(alias); branchAccess != probeUnrelated {
				if branchAccess == probeUnusable && extra {
					// The probe SQL has no nested queries or other relations.
					// A policy can keep the prefix equality out of the Index Cond.
					return p.SubplanName, probeInconclusive
				}
				return p.SubplanName, branchAccess
			}
		}
		return "", probeUnrelated
	}
	for i := range p.Plans {
		childName, childAccess := p.Plans[i].predecessorAccess(alias)
		if childAccess == probeUnrelated {
			continue
		}
		// The same named subplan can be attached to several candidate
		// scans. Check every copy and treat distinct matches as ambiguous.
		if access != probeUnrelated && (name == "" || name != childName) {
			return "", probeInconclusive
		}
		name = childName
		access = max(access, childAccess)
	}
	return name, access
}

func (p *probePlanNode) probeAccess(alias string) (access probeAccess, extra bool) {
	switch {
	case matchesProbeAlias(p.Alias, alias):
		access = probeUnusable
		switch p.NodeType {
		case "Index Scan", "Index Only Scan":
			if boundsProbe(p.IndexCond, p.Alias) {
				access = probeUsable
			}
		}
	case p.Relation != "":
		extra = true
	}
	for i := range p.Plans {
		child := &p.Plans[i]
		if child.Relationship == "InitPlan" || child.Relationship == "SubPlan" {
			extra = true
			continue
		}
		childAccess, childExtra := child.probeAccess(alias)
		access = max(access, childAccess)
		extra = extra || childExtra
	}
	if access != probeUnrelated && (p.NodeType == "Sort" || p.NodeType == "Incremental Sort") {
		return probeUnusable, extra
	}
	return access, extra
}

func matchesProbeAlias(actual, alias string) bool {
	if actual == alias {
		return true
	}
	// PostgreSQL adds numeric suffixes when disambiguating relation aliases.
	suffix, ok := strings.CutPrefix(actual, alias+"_")
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}

var (
	probePrefixEquality = regexp.MustCompile(`\bsubstr\(coalesce\(([a-z_][a-z_0-9]*)\.order_key,([a-z_][a-z_0-9]*)\.topic\),1,255\)\)*=`)
	probeSequenceBound  = regexp.MustCompile(`\b([a-z_][a-z_0-9]*)\.seq(?:\)|::[a-z_0-9.]+)*<[^=>]`)
)

func boundsProbe(indexCond, alias string) bool {
	// JSON EXPLAIN provides the conditions as SQL text, in index-column order.
	// Match the probe operands on this scan's alias, ignoring deparser quoting,
	// whitespace and case. A trailing prefix condition cannot bound a seq-first scan.
	cond := strings.Map(func(r rune) rune {
		if r == '"' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, indexCond)
	for _, seq := range probeSequenceBound.FindAllStringSubmatchIndex(cond, -1) {
		if cond[seq[2]:seq[3]] != alias {
			continue
		}
		for _, prefix := range probePrefixEquality.FindAllStringSubmatch(cond[:seq[0]], -1) {
			if prefix[1] == alias && prefix[2] == alias {
				return true
			}
		}
		return false
	}
	return false
}
