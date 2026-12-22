// Package changelog resolves reverts, renders release notes as markdown,
// and splices or reads release sections in changelog files.
package changelog

import (
	"strings"

	"github.com/brc-dd/gh-bump/internal/commit"
)

// Revertible is the minimal commit view needed for revert resolution.
// Non-conventional commits participate so reverting them hides the revert too.
type Revertible struct {
	SHA     string
	Parents []string
	Header  string
	Reverts *commit.Revert
}

// ResolveReverts determines which commits survive reverts within a range.
// items must be ordered newest first (as git log --topo-order returns).
// The returned slice is parallel to items: true means the commit stays visible.
func ResolveReverts(items []Revertible) []bool {
	type effect struct {
		targets []string
		removed bool
	}

	visible := make(map[string]bool, len(items))
	effects := make(map[string]effect)
	bySHA := make(map[string]int, len(items))
	for i, item := range items {
		bySHA[item.SHA] = i
	}

	older := make([]int, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		target := -1
		if item.Reverts != nil {
			target = findReverted(items, older, item.Reverts)
		}
		if target < 0 {
			visible[item.SHA] = true
		} else {
			targetSHA := items[target].SHA
			next, exists := effects[targetSHA]
			if exists {
				next.removed = !next.removed
			} else {
				next = effect{
					targets: append([]string{targetSHA}, mergedCommits(items, target, bySHA)...),
					removed: true,
				}
			}
			for _, sha := range next.targets {
				if next.removed {
					delete(visible, sha)
				} else {
					visible[sha] = true
				}
			}
			effects[item.SHA] = next
		}
		older = append(older, i)
	}

	mask := make([]bool, len(items))
	for i, item := range items {
		mask[i] = visible[item.SHA]
	}
	return mask
}

func findReverted(items []Revertible, older []int, rev *commit.Revert) int {
	for k := len(older) - 1; k >= 0; k-- {
		cand := items[older[k]]
		if rev.SHA != "" {
			if strings.HasPrefix(cand.SHA, rev.SHA) {
				return older[k]
			}
			continue
		}
		if cand.Header == rev.Header {
			return older[k]
		}
		if title, _ := commit.SplitPRSuffix(cand.Header); title == rev.Header {
			return older[k]
		}
	}
	return -1
}

// mergedCommits returns commits reachable from non-first parents of merge
// that are not reachable from its first parent, within items.
func mergedCommits(items []Revertible, merge int, bySHA map[string]int) []string {
	parents := items[merge].Parents
	if len(parents) < 2 {
		return nil
	}
	reachable := func(roots []string) map[string]bool {
		seen := make(map[string]bool)
		stack := append([]string(nil), roots...)
		for len(stack) > 0 {
			sha := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			idx, ok := bySHA[sha]
			if !ok || seen[sha] {
				continue
			}
			seen[sha] = true
			stack = append(stack, items[idx].Parents...)
		}
		return seen
	}

	mainline := reachable(parents[:1])
	branch := reachable(parents[1:])
	var out []string
	for _, item := range items {
		if branch[item.SHA] && !mainline[item.SHA] {
			out = append(out, item.SHA)
			delete(branch, item.SHA)
		}
	}
	return out
}
