// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/altessa-s/go-atlas/internal/sqldialect"
	"github.com/altessa-s/go-atlas/reliability/outbox"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

// The first indkey entry is zero because the ordering key is an expression.
// bytea and bigint are noncollatable. A trailing key leaves the leading
// ordering intact. indnkeyatts excludes INCLUDE columns.
const orderIndexQuery = `SELECT COALESCE(pg_catalog.json_agg(pg_catalog.json_build_object(
	'expression', i.indexprs::pg_catalog.text, 'predicate', i.indpred::pg_catalog.text,
	'key', k.attnum::pg_catalog.text, 'topic', topic.attnum::pg_catalog.text,
	'status', status.attnum::pg_catalog.text, 'collation', status.attcollation::pg_catalog.text
)), '[]'::pg_catalog.json)
FROM pg_catalog.pg_index AS i
JOIN pg_catalog.pg_class AS c ON c.oid = i.indexrelid
JOIN pg_catalog.pg_am AS am ON am.oid = c.relam
JOIN pg_catalog.pg_attribute AS seq ON seq.attrelid = i.indrelid AND seq.attnum = i.indkey[1]
JOIN pg_catalog.pg_attribute AS k ON k.attrelid = i.indrelid AND k.attname = 'order_key'
JOIN pg_catalog.pg_attribute AS topic ON topic.attrelid = i.indrelid AND topic.attname = 'topic'
JOIN pg_catalog.pg_attribute AS status ON status.attrelid = i.indrelid AND status.attname = 'status'
JOIN pg_catalog.pg_opclass AS key_ops ON key_ops.oid = i.indclass[0]
JOIN pg_catalog.pg_opclass AS seq_ops ON seq_ops.oid = i.indclass[1]
WHERE i.indrelid = pg_catalog.to_regclass($1) AND i.indisvalid AND i.indisready AND i.indislive
  AND am.amname = 'btree' AND i.indnkeyatts >= 2 AND i.indkey[0] = 0 AND seq.attname = 'seq'
  AND i.indoption[0] = 0 AND i.indoption[1] = 0
  AND i.indcollation[0] = 0 AND i.indcollation[1] = 0
  AND key_ops.opcdefault AND key_ops.opcintype = 'pg_catalog.bytea'::pg_catalog.regtype
  AND seq_ops.opcdefault AND seq_ops.opcintype = seq.atttypid`

type orderIndexCandidate struct {
	Expression, Predicate         string
	Key, Topic, Status, Collation string
}

func (s *Store) checkOrderIndex(ctx context.Context, row interface{ Scan(...any) error }) error {
	var data []byte
	if err := row.Scan(&data); err != nil {
		return sqldialect.SafeError(nil, "check PostgreSQL outbox ordering index", err)
	}
	var candidates []orderIndexCandidate
	if err := json.Unmarshal(data, &candidates); err != nil {
		return coreerrs.WrapOperation(err, "decode PostgreSQL outbox ordering indexes")
	}

	uncertain := false
	for _, candidate := range candidates {
		switch candidate.check() {
		case indexVerified:
			s.orderIndexVerified.Store(true)
			return nil
		case indexUncertain:
			uncertain = true
		case indexIncompatible:
			continue
		}
	}
	if !uncertain {
		return coreerrs.Wrapf(coreerrs.ErrFailedPrecondition,
			"outbox table %s requires a valid PostgreSQL ordering index. Rebuild the invalid index or apply: "+
				"CREATE INDEX ON %s (%s, seq) WHERE status IN %s", s.table, s.table, orderIndexExpression, undeliveredStatuses)
	}

	s.orderIndexVerified.Store(true)
	if s.orderIndexWarned.CompareAndSwap(false, true) {
		s.logger.WarnContext(ctx, "could not verify the PostgreSQL outbox ordering index expression or partial predicate; "+
			"an incompatible index can cause slow ordered claims", "table", s.table)
	}
	return nil
}

const (
	orderKeyPrefixLength = 255
	textTypeOID          = "25"
	varNode              = "VAR"
	falseField           = "false"
)

type indexCheck int

const (
	indexIncompatible indexCheck = iota
	indexUncertain
	indexVerified
)

// pg_node_tree is a PostgreSQL internal format. Recognize only the expression
// and predicate shapes we can prove. An unknown format must never reject an
// installation. Built-in OIDs below are bootstrap OIDs, shared across versions.
func (c orderIndexCandidate) check() indexCheck {
	if key := c.checkKey(); key != indexVerified {
		return key
	}
	if !c.matchesPredicate() {
		return indexUncertain
	}
	return indexVerified
}

func (c orderIndexCandidate) checkKey() indexCheck {
	exprs := readIndexTree(c.Expression)
	if len(exprs.children) == 0 {
		return indexUncertain
	}
	key := exprs.children[0]
	args := key.fields[":args"].children
	// With this known function and shape we can rule out a different
	// source columns by their attribute numbers.
	if key.kind != "FUNCEXPR" || key.value(":funcid") != "2085" || len(args) != 3 {
		return indexUncertain
	}
	coalesce := args[0].fields[":args"].children
	if args[0].kind != "COALESCEEXPR" || len(coalesce) != 2 || coalesce[0].kind != varNode || coalesce[1].kind != varNode {
		return indexUncertain
	}
	left, right := coalesce[0].value(":varattno"), coalesce[1].value(":varattno")
	if left == "" || right == "" {
		return indexUncertain
	}
	if left != c.Key || right != c.Topic {
		return indexIncompatible
	}
	if !args[1].intConstant(1) || !args[2].intConstant(orderKeyPrefixLength) {
		return indexUncertain
	}
	return indexVerified
}

func (c orderIndexCandidate) matchesPredicate() bool {
	list := readIndexTree(c.Predicate)
	// PostgreSQL stores indpred as a list of implicit AND clauses.
	if len(list.children) != 1 {
		return false
	}
	pred := list.children[0]
	if pred.kind != "SCALARARRAYOPEXPR" || pred.value(":opno") != "98" ||
		pred.value(":useOr") != "true" || pred.value(":inputcollid") != c.Collation {
		return false
	}
	args := pred.fields[":args"].children
	const equalityOperands = 2
	if len(args) != equalityOperands {
		return false
	}
	status, array := args[0], args[1]
	if status.kind == "RELABELTYPE" && status.value(":resulttype") == textTypeOID {
		status = status.fields[":arg"]
	}
	if status.kind != varNode || status.value(":varattno") != c.Status {
		return false
	}
	if array.kind == "ARRAYCOERCEEXPR" {
		elem := array.fields[":elemexpr"]
		if array.value(":resulttype") != "1009" || elem.kind != "RELABELTYPE" ||
			elem.value(":resulttype") != textTypeOID || elem.fields[":arg"].kind != "CASETESTEXPR" {
			return false
		}
		array = array.fields[":arg"]
	}
	if (array.kind != "ARRAYEXPR" && array.kind != "ARRAY") || array.value(":multidims") != falseField {
		return false
	}
	elements := array.fields[":elements"].children
	want := []outbox.Status{outbox.StatusPending, outbox.StatusInProgress, outbox.StatusFailed}
	if len(elements) != len(want) {
		return false
	}
	for i, status := range want {
		if !elements[i].textConstant(string(status)) {
			return false
		}
	}
	return true
}

type indexNode struct {
	kind     string
	fields   map[string]indexNode
	children []indexNode
	used     int
}

func (n indexNode) value(field string) string { return n.fields[field].kind }

var indexTreeDelimiters = strings.NewReplacer("{", " { ", "}", " } ", "(", " ( ", ")", " ) ", "[", " [ ", "]", " ] ")

func readIndexTree(tree string) indexNode {
	// Canonical nodes have no escaped tokens. Leave extension nodes and
	// other inputs that need the full PostgreSQL lexer unverified.
	if strings.Contains(tree, "\\") {
		return indexNode{}
	}
	tokens := strings.Fields(indexTreeDelimiters.Replace(tree))
	node := parseIndexNode(tokens, 0)
	if node.used != len(tokens) {
		return indexNode{}
	}
	return node
}

// parseIndexNode handles the nodes, lists and Datum bytes in the built-in
// expressions. Bound recursion for deeply nested migration expressions.
func parseIndexNode(tokens []string, depth int) indexNode {
	const maxDepth = 12
	if len(tokens) == 0 || depth > maxDepth {
		return indexNode{}
	}
	switch tokens[0] {
	case "{":
		return parseIndexFields(tokens, depth)
	case "(", "[":
		closeToken := ")"
		if tokens[0] == "[" {
			closeToken = "]"
		}
		n := indexNode{kind: tokens[0], used: 1}
		for n.used < len(tokens) && tokens[n.used] != closeToken {
			child := parseIndexNode(tokens[n.used:], depth+1)
			if child.used == 0 {
				return indexNode{}
			}
			n.children = append(n.children, child)
			n.used += child.used
		}
		if n.used == len(tokens) {
			return indexNode{}
		}
		n.used++
		return n
	case "}", ")", "]":
		return indexNode{}
	default:
		return indexNode{kind: tokens[0], used: 1}
	}
}

func parseIndexFields(tokens []string, depth int) indexNode {
	const nodeHeader = 2 // opening brace and node tag
	if len(tokens) <= nodeHeader {
		return indexNode{}
	}
	n := indexNode{kind: tokens[1], fields: make(map[string]indexNode), used: nodeHeader}
	for n.used < len(tokens) && tokens[n.used] != "}" {
		field := tokens[n.used]
		if !strings.HasPrefix(field, ":") {
			return indexNode{}
		}
		child := parseIndexNode(tokens[n.used+1:], depth+1)
		if child.used == 0 {
			return indexNode{}
		}
		n.used += child.used + 1
		// A serialized Datum has a length followed by a byte list.
		if field == ":constvalue" && n.used < len(tokens) && tokens[n.used] == "[" {
			child = parseIndexNode(tokens[n.used:], depth+1)
			if child.used == 0 {
				return indexNode{}
			}
			n.used += child.used
		}
		n.fields[field] = child
	}
	if n.used == len(tokens) {
		return indexNode{}
	}
	n.used++
	return n
}

func (n indexNode) intConstant(value byte) bool {
	data := n.fields[":constvalue"].children
	const datum32, datum64 = 4, 8
	if n.kind != "CONST" || n.value(":consttype") != "23" || n.value(":constisnull") != falseField ||
		(len(data) != datum32 && len(data) != datum64) {
		return false
	}
	// Positive one-byte integers occupy one end of the native Datum.
	// PostgreSQL prints each byte as C char, whose signedness varies.
	for i, node := range data {
		if node.kind == "0" {
			continue
		}
		if (i != 0 && i != len(data)-1) ||
			(node.kind != strconv.Itoa(int(value)) && node.kind != strconv.Itoa(int(int8(value)))) { //nolint:gosec // signed byte
			return false
		}
	}
	return (data[0].kind == "0") != (data[len(data)-1].kind == "0")
}

func (n indexNode) textConstant(value string) bool {
	const varlenaHeader = 4
	data := n.fields[":constvalue"].children
	if n.kind != "CONST" || n.value(":constisnull") != falseField ||
		(n.value(":consttype") != textTypeOID && n.value(":consttype") != "1043") || len(data) != varlenaHeader+len(value) {
		return false
	}
	for i, b := range []byte(value) {
		if data[varlenaHeader+i].kind != strconv.Itoa(int(b)) {
			return false
		}
	}
	return true
}
