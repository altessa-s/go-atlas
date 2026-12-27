// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import "strconv"

func (d *document) resolveReferences() error {
	edges := make(map[*node][]*node)
	pending := []*node{d.root}
	for len(pending) > 0 {
		n := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		pending = append(pending, n.children...)
		for _, name := range [...]string{attrFill, attrStroke, attrClipPath} {
			if id := reference(n.attrs[name]); id != "" {
				target := d.ids[id]
				if target == nil || !validTarget(name, target.name) {
					delete(n.attrs, name)
					d.report.RemovedAttributes++
				} else {
					edges[n] = append(edges[n], target)
				}
			}
		}
	}
	return checkCycles(edges)
}

func validTarget(attribute, target string) bool {
	if attribute == attrClipPath {
		return target == tagClipPath
	}
	return isGradient(target)
}

// checkCycles is defense in depth. Gradients and clip paths have no outgoing
// references in this vocabulary, so a document that survived parsing cannot
// form a cycle. The walk still rejects one if a later tag adds edges.
func checkCycles(edges map[*node][]*node) error {
	type visit uint8
	const (
		visiting visit = iota + 1
		visited
	)
	state := make(map[*node]visit)
	var walk func(*node) bool
	walk = func(n *node) bool {
		switch state[n] {
		case visiting:
			return false
		case visited:
			return true
		}
		state[n] = visiting
		for _, target := range edges[n] {
			if !walk(target) {
				return false
			}
		}
		state[n] = visited
		return true
	}
	for n := range edges {
		if !walk(n) {
			return ErrReferenceCycle
		}
	}
	return nil
}

const idPrefix = "atlas-svg-"

// rewriteIDs replaces attacker-chosen identifiers with deterministic names.
// Only gradients and clip paths keep an id, and those names are what a
// sanitized document is allowed to introduce into a host page.
func (d *document) rewriteIDs() {
	defined := make([]*node, 0)
	var collect func(*node)
	collect = func(n *node) {
		if _, ok := n.attrs["id"]; ok {
			defined = append(defined, n)
		}
		for _, child := range n.children {
			collect(child)
		}
	}
	collect(d.root)
	mapping := make(map[string]string, len(defined))
	for i, n := range defined {
		next := idPrefix + strconv.Itoa(i+1)
		mapping[n.attrs["id"]] = next
		n.attrs["id"] = next
	}
	var rewrite func(*node)
	rewrite = func(n *node) {
		for _, name := range [...]string{attrFill, attrStroke, attrClipPath} {
			id := reference(n.attrs[name])
			if next, ok := mapping[id]; ok && id != "" {
				n.attrs[name] = "url(#" + next + ")"
			}
		}
		for _, child := range n.children {
			rewrite(child)
		}
	}
	rewrite(d.root)
}
