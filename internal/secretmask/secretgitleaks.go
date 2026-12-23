// Secret detection by the rules of gitleaks (https://github.com/gitleaks/gitleaks, v8.30.1),
// next to the hand-written secretPatterns. Its rules are compiled into the binary as data
// (secretrules/rules_gen.go, which keeps the notice too), so the licence notice is kept here:
//
// MIT License
//
// Copyright (c) 2019 Zachary Rice
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

package secretmask

import (
	"index/suffixarray"
	"slices"
	"sort"
	"strings"

	"github.com/jj-scoll/broodhall/cmd/guardrails/secretrules"
)

// gitleaksSpans is every occurrence of every value the gitleaks rules report in s, named by
// rule ID (a slug already). secretrules evaluates them with no decoding and no
// "gitleaks:allow" escape, and without generic-api-key (it matches key = value pairs by name
// and entropy, which is the key-name masking's job, and is the main source of false
// positives on command lines).
func gitleaksSpans(s string) []Span {
	var found []secretrules.Finding
	seen := map[secretrules.Finding]bool{}
	for _, f := range secretrules.Scan(s) {
		if f.Secret != "" && !seen[f] {
			seen[f] = true
			found = append(found, f)
		}
	}
	// Searching the text once per value is fine for a few values and quadratic for thousands,
	// so many values share an index of the text.
	var index *suffixarray.Index
	if len(found) > maxPlainSearches {
		index = suffixarray.New([]byte(s))
	}
	var out []Span
	for _, f := range found {
		for _, at := range occurrences(s, f.Secret, index) {
			out = append(out, Span{f.RuleID, at, at + len(f.Secret)})
		}
	}
	return out
}

// maxPlainSearches is about where building an index of the text costs less than searching it
// once per value.
const maxPlainSearches = 100

// occurrences is where v is in s, left to right and without overlap. index is an index of s,
// or nil to search s itself.
func occurrences(s, v string, index *suffixarray.Index) (out []int) {
	if index == nil {
		for at := 0; ; {
			i := strings.Index(s[at:], v)
			if i < 0 {
				return out
			}
			out = append(out, at+i)
			at += i + len(v)
		}
	}
	all := index.Lookup([]byte(v), -1)
	slices.Sort(all)
	free := 0
	for _, at := range all {
		if at >= free {
			out = append(out, at)
			free = at + len(v)
		}
	}
	return out
}

// withoutOverlap is the spans of extra that touch none of base, so where a hand-written
// pattern and a gitleaks rule find the same value the pattern keeps its name and mask.
func withoutOverlap(extra, base []Span) []Span {
	// base as ranges in order that do not overlap, so one binary search answers for each span.
	var taken []Span
	for _, b := range slices.SortedFunc(slices.Values(base), func(a, b Span) int { return a.Start - b.Start }) {
		if n := len(taken); n > 0 && b.Start < taken[n-1].End {
			taken[n-1].End = max(taken[n-1].End, b.End)
		} else {
			taken = append(taken, b)
		}
	}
	var out []Span
	for _, e := range extra {
		i := sort.Search(len(taken), func(i int) bool { return taken[i].End > e.Start })
		if i == len(taken) || taken[i].Start >= e.End {
			out = append(out, e)
		}
	}
	return out
}
