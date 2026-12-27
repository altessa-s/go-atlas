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
	_, access := plan.predecessorAccess(alias)
	require.Equal(t, probeUsable, access)

	plan.Plans = append(plan.Plans, predecessor)
	_, access = plan.predecessorAccess(alias)
	require.Equal(t, probeInconclusive, access)

	index.IndexCond = "(earlier_2.seq < $1)"
	plan.Plans = []probePlanNode{plan.Plans[0], {NodeType: "Limit", Relationship: "SubPlan", Plans: []probePlanNode{index}}}
	_, access = plan.predecessorAccess(alias)
	require.Equal(t, probeUnusable, access)
}

func TestPredecessorPlanRepeatedPartitionSubplan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, subplan, condition string
		want                     probeAccess
	}{
		{"same subplan", "SubPlan 1", "((substr(COALESCE(earlier_2.order_key, earlier_2.topic), 1, 255) = $0) AND (earlier_2.seq < $1))", probeUsable},
		{"unbounded copy", "SubPlan 1", "earlier_2.seq < $1", probeUnusable},
		{"different subplan", "SubPlan 2", "earlier_2.seq < $1", probeInconclusive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := probePlanNode{NodeType: "Limit", Relationship: "SubPlan", SubplanName: "SubPlan 1", Plans: []probePlanNode{{
				NodeType: "Index Scan", Relation: "outbox_first", Alias: "earlier_1",
				IndexCond: "((substr(COALESCE(earlier_1.order_key, earlier_1.topic), 1, 255) = $0) AND (earlier_1.seq < $1))",
			}}}
			second := probePlanNode{NodeType: "Limit", Relationship: "SubPlan", SubplanName: tc.subplan, Plans: []probePlanNode{{
				NodeType: "Index Scan", Relation: "outbox_second", Alias: "earlier_2", IndexCond: tc.condition,
			}}}
			plan := probePlanNode{NodeType: "Append", Plans: []probePlanNode{
				{NodeType: "Seq Scan", Alias: "candidate_1", Plans: []probePlanNode{first}},
				{NodeType: "Seq Scan", Alias: "candidate_2", Plans: []probePlanNode{second}},
			}}
			_, access := plan.predecessorAccess("earlier")
			require.Equal(t, tc.want, access)
		})
	}
}
