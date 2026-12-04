// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPredecessorPlanScopesAccessByAlias(t *testing.T) {
	t.Parallel()
	const alias = "earlier"
	policy := probePlanNode{NodeType: "Seq Scan", Relation: "outbox", Alias: "policy_outbox"}
	index := probePlanNode{
		NodeType: "Index Scan",
		Relation: "outbox_partition",
		Alias:    "earlier_2",
		IndexCond: `(("pg_catalog"."substr"(COALESCE("earlier_2"."order_key", "earlier_2"."topic"), 1, 255) = $0)` +
			` AND (("earlier_2"."seq")::bigint < $1))`,
	}
	predecessor := probePlanNode{
		NodeType: "Limit", Relationship: "SubPlan",
		Plans: []probePlanNode{
			{NodeType: "Nested Loop", Plans: []probePlanNode{
				index,
				{NodeType: "Sort", Plans: []probePlanNode{policy}},
			}},
		},
	}
	plan := probePlanNode{Plans: []probePlanNode{
		{NodeType: "Limit", Relationship: "SubPlan", Plans: []probePlanNode{policy}},
		predecessor,
	}}
	matches, access := plan.predecessorAccess(alias)
	require.Equal(t, 1, matches)
	require.Equal(t, probeUsable, access)

	plan.Plans = append(plan.Plans, predecessor)
	matches, _ = plan.predecessorAccess(alias)
	require.Equal(t, 2, matches)

	index.IndexCond = "(earlier_2.seq < $1)"
	plan.Plans = []probePlanNode{plan.Plans[0], {NodeType: "Limit", Relationship: "SubPlan", Plans: []probePlanNode{index}}}
	matches, access = plan.predecessorAccess(alias)
	require.Equal(t, 1, matches)
	require.Equal(t, probeUnusable, access)
}
