package secretmask

import (
	"crypto/sha256"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jj-scoll/broodhall/cmd/guardrails/secretrules"
)

// curlLogins is JSON with n different `curl -u` logins, each a secret of its own.
func curlLogins(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`"curl -u u%05d:p%05dxqKv7Tz"`, i, i)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// Text with tens of thousands of different secrets is masked in seconds. Searching the whole
// text once for each secret, or comparing each value with every other one, took 25 s here.
func TestManyDifferentSecretsStayFast(t *testing.T) {
	in, at := curlLogins(36000), time.Now()
	got := New([]byte("k")).MaskNarrow(in)
	if took := time.Since(at); took > 10*time.Second {
		t.Errorf("masking %d KB took %v", len(in)/1024, took)
	}
	if strings.Contains(got, ":p") {
		t.Error("a password is still readable")
	}
}

// Every occurrence of every reported secret is found, whether there are few or many of them:
// the same spans, in the same order, as one plain search per secret.
func TestGitleaksSpansMatchesPlainSearch(t *testing.T) {
	for _, n := range []int{1, 40, 400} {
		var b strings.Builder
		for i := range n {
			token := fmt.Sprintf("dop_v1_%x", sha256.Sum256([]byte{byte(i), byte(i >> 8)}))
			// Again later, and inside a longer word.
			fmt.Fprintf(&b, "a %s b\nx%sx\n", token, token)
		}
		// A value that overlaps itself where it is repeated.
		in := b.String() + "curl -u xY7k:q9xY7k\nxY7k:q9xY7k:q9xY7k:q9xY7k"
		var want []Span
		seen := map[secretrules.Finding]bool{}
		for _, f := range secretrules.Scan(in) {
			if f.Secret == "" || seen[f] {
				continue
			}
			seen[f] = true
			for at := 0; ; {
				i := strings.Index(in[at:], f.Secret)
				if i < 0 {
					break
				}
				want = append(want, Span{f.RuleID, at + i, at + i + len(f.Secret)})
				at += i + len(f.Secret)
			}
		}
		if len(want) != 2*n+3 {
			t.Fatalf("n=%d: a plain search finds %d values, want %d", n, len(want), 2*n+3)
		}
		if got := gitleaksSpans(in); !slices.Equal(got, want) {
			t.Errorf("n=%d: %d spans, want %d", n, len(got), len(want))
		}
	}
}

// withoutOverlap keeps exactly the spans that share no byte with any base span.
func TestWithoutOverlapMatchesPairwiseCheck(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	random := func(n int) (out []Span) {
		for range n {
			from := r.Intn(200)
			out = append(out, Span{"p", from, from + 1 + r.Intn(12)})
		}
		return out
	}
	for range 2000 {
		extra, base := random(r.Intn(12)), random(r.Intn(12))
		before := slices.Clone(base)
		var want []Span
		for _, e := range extra {
			if !slices.ContainsFunc(base, func(b Span) bool { return e.Start < b.End && b.Start < e.End }) {
				want = append(want, e)
			}
		}
		if got := withoutOverlap(extra, base); !slices.Equal(got, want) {
			t.Fatalf("extra %v base %v\n got %v\nwant %v", extra, base, got, want)
		}
		if !slices.Equal(base, before) {
			t.Fatal("base was reordered")
		}
	}
}
