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
	"time"

	"github.com/altessa-s/go-atlas/reliability/outbox"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

const (
	explainProbe     = "EXPLAIN (FORMAT JSON) "
	claimProbeBudget = time.Second
)

var errProbeScan = errors.New("outbox predecessor probe requires a scan or sort outside the index")

func (s *Store) checkProbeForClaim(ctx context.Context) error {
	if s.probeReady.Load() {
		return nil
	}
	// Reserve part of the claim's deadline for the real claim even if
	// validation stalls. Schema setup uses its caller's context directly.
	budget := claimProbeBudget
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2) //nolint:mnd // Reserve half the remaining deadline for dispatch.
	}
	checkCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	err := s.checkPredecessorPlan(checkCtx)
	switch {
	case errors.Is(err, errProbeScan):
		return err
	case err != nil && ctx.Err() == nil && s.probeErrorLogged.CompareAndSwap(false, true):
		s.logger.ErrorContext(ctx, "could not explain outbox predecessor probe", "table", s.table, "error", err.Error())
	}
	return nil
}

func (s *Store) checkPredecessorPlan(ctx context.Context) error {
	if s.probeReady.Load() {
		return nil
	}
	select {
	case s.probeCheck <- struct{}{}:
		defer func() { <-s.probeCheck }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.probeReady.Load() {
		return nil
	}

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
		// correlated to a candidate. EXPLAIN without ANALYZE takes no row locks.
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
	// The nearest-predecessor SELECT is the claim's only limited SubPlan.
	probe := result[0].Plan.predecessor()
	if probe == nil {
		return errors.New("nearest-predecessor subplan missing from the outbox claim plan")
	}
	if probe.needsScanOrSort() {
		return fmt.Errorf("%w: %w on %s. Rebuild any invalid index left by a failed CREATE INDEX CONCURRENTLY, or create an index with: "+
			"CREATE INDEX ON %s (%s, seq) WHERE status IN %s",
			coreerrs.ErrFailedPrecondition, errProbeScan, s.table, s.table, postgresOrderPrefix, undeliveredStatuses)
	}
	s.probeReady.Store(true)
	return nil
}

type probePlanNode struct {
	NodeType     string          `json:"Node Type"`
	Relationship string          `json:"Parent Relationship"`
	Relation     string          `json:"Relation Name"`
	Plans        []probePlanNode `json:"Plans"`
}

func (p *probePlanNode) predecessor() *probePlanNode {
	if p.Relationship == "SubPlan" && p.NodeType == "Limit" {
		return p
	}
	for i := range p.Plans {
		if probe := p.Plans[i].predecessor(); probe != nil {
			return probe
		}
	}
	return nil
}

func (p *probePlanNode) needsScanOrSort() bool {
	switch p.NodeType {
	case "Sort", "Incremental Sort":
		// The ordinary status index can return candidate rows but cannot
		// produce the nearest predecessor in probe order.
		return true
	case "Seq Scan", "Bitmap Heap Scan", "Tid Scan", "Tid Range Scan":
		if p.Relation != "" {
			return true
		}
	}
	for i := range p.Plans {
		// A separate InitPlan or SubPlan can read another relation.
		if child := &p.Plans[i]; child.Relationship != "InitPlan" && child.Relationship != "SubPlan" && child.needsScanOrSort() {
			return true
		}
	}
	return false
}
