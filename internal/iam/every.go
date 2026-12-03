// SPDX-License-Identifier: MIT OR Apache-2.0

package iam

import "strings"

// AllowsAll reports whether id may perform action on every resource that
// resource names, whatever the conditions of the request. A resource ending
// in "*" names every longer ARN that starts with the rest, so
// "arn:aws:s3:::b/*" is every object of bucket b; any other resource names
// itself.
//
// It is for requests that answer about many resources at once (counting the
// documents of a bucket tells about the contents of all its objects), and it
// errs on the side of refusing: an Allow counts only when it covers every
// resource and has no condition, and a Deny refuses when it may apply to one
// of the resources, in part or under a condition. Root and the service
// accounts of root are always allowed.
func (s *Store) AllowsAll(id Identity, action, resource string) bool {
	if id.Root {
		return true
	}
	vars := map[string]string{"aws:username": id.Username, "aws:userid": id.Username}
	if !id.unrestricted && !allowsAll(action, resource, vars, id.policies) {
		return false
	}
	for _, p := range id.sessions {
		if !allowsAll(action, resource, vars, []*Policy{p}) {
			return false
		}
	}
	return true
}

func allowsAll(action, resource string, vars map[string]string, policies []*Policy) bool {
	allowed := false
	for _, p := range policies {
		if p == nil {
			continue
		}
		for i := range p.Statement {
			st := &p.Statement[i]
			if !st.hasAction(action) {
				continue
			}
			if st.Effect == "Deny" {
				if st.reachesAny(resource, vars) {
					return false
				}
			} else if st.reachesAll(resource, vars) {
				allowed = true
			}
		}
	}
	return allowed
}

// hasAction reports whether the statement is about action.
func (st *Statement) hasAction(action string) bool {
	if len(st.Action) > 0 && !matchAny(st.Action, action, true, nil) {
		return false
	}
	return len(st.NotAction) == 0 || !matchAny(st.NotAction, action, true, nil)
}

// reachesAny reports whether the statement may apply to one of the
// resources resource names, taking its conditions and principals to hold.
func (st *Statement) reachesAny(resource string, vars map[string]string) bool {
	if len(st.Resource) > 0 && !anyPattern(st.Resource, resource, vars, overlaps) {
		return false
	}
	return len(st.NotResource) == 0 || !anyPattern(st.NotResource, resource, vars, covers)
}

// reachesAll reports whether the statement applies to every resource that
// resource names, whatever the request.
func (st *Statement) reachesAll(resource string, vars map[string]string) bool {
	if len(st.Condition) > 0 || st.Principal != nil || st.NotPrincipal != nil {
		return false
	}
	if len(st.Resource) > 0 && !anyPattern(st.Resource, resource, vars, covers) {
		return false
	}
	return len(st.NotResource) == 0 || !anyPattern(st.NotResource, resource, vars, overlaps)
}

func anyPattern(patterns []string, resource string, vars map[string]string, f func(pattern, resource string) bool) bool {
	for _, p := range patterns {
		if f(expandVars(p, vars), resource) {
			return true
		}
	}
	return false
}

// overlaps reports whether pattern matches one of the resources resource
// names (see AllowsAll).
func overlaps(pattern, resource string) bool {
	prefix, many := strings.CutSuffix(resource, "*")
	if !many {
		return Wildcard(pattern, resource)
	}
	// What remains of the pattern after the prefix matches some name.
	st := after(pattern, prefix)
	for j := 0; j < len(pattern); j++ {
		if st[j] {
			return true
		}
	}
	return false
}

// covers reports whether pattern matches every resource that resource
// names. It may say no for a pattern that does (when only several ways of
// matching the prefix together cover every name), which only refuses.
func covers(pattern, resource string) bool {
	prefix, many := strings.CutSuffix(resource, "*")
	if !many {
		return Wildcard(pattern, resource)
	}
	st := after(pattern, prefix)
	for j := 0; j < len(pattern); j++ {
		if st[j] && matchesAnyName(pattern[j:]) {
			return true
		}
	}
	return false
}

// matchesAnyName reports whether a pattern matches every non-empty string:
// only '*' and '?', at least one '*' and at most one '?'.
func matchesAnyName(rest string) bool {
	stars, ones := 0, 0
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '*':
			stars++
		case '?':
			ones++
		default:
			return false
		}
	}
	return stars > 0 && ones <= 1
}

// after returns where matching pattern (as Wildcard does) can stand after
// the bytes of prefix: st[j] is set when pattern[:j] can match prefix with
// pattern[j:] still to match what follows.
func after(pattern, prefix string) []bool {
	cur := make([]bool, len(pattern)+1)
	cur[0] = true
	stars := func(st []bool) {
		for j := 0; j < len(pattern); j++ {
			if st[j] && pattern[j] == '*' {
				st[j+1] = true
			}
		}
	}
	stars(cur)
	for i := 0; i < len(prefix); i++ {
		next := make([]bool, len(pattern)+1)
		for j := 0; j < len(pattern); j++ {
			if !cur[j] {
				continue
			}
			switch c := pattern[j]; {
			case c == '*':
				next[j] = true
			case c == '?' || c == prefix[i]:
				next[j+1] = true
			}
		}
		stars(next)
		cur = next
	}
	return cur
}
