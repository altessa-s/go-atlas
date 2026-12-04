// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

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
