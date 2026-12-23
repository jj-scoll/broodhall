package main

// What the local git log says about the pull requests that work state and handoffs name: an
// open item whose pull requests are all merged is marked (never closed), and a claimed handoff
// says what happened since it was written. Local only: no network and no model.

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// memdLogTimeout bounds the one git log a context build or a work_state_read runs. It
	// runs inside the SessionStart budget; past it nothing is marked.
	memdLogTimeout = 500 * time.Millisecond
	memdLogCommits = 5000

	prMergedMark = " [PR merged, close?]"
	// sinceMaxPRs caps the numbers the handoff's "since" line lists.
	sinceMaxPRs = 8
)

// memdGit runs one read-only git command in dir and returns what it printed. A var so tests can
// simulate a slow or missing git.
var memdGit = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	for _, e := range os.Environ() {
		// dir alone picks the repository.
		if !strings.HasPrefix(e, "GIT_DIR=") && !strings.HasPrefix(e, "GIT_WORK_TREE=") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = 100 * time.Millisecond
	return cmd.Output()
}

// originBranchRefs name origin's default branch, the surest first.
var originBranchRefs = []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"}

// originBranch is the first of originBranchRefs that the checkout at dir has, "" when none.
func originBranch(ctx context.Context, dir string) (string, error) {
	out, err := memdGit(ctx, dir, append([]string{"for-each-ref", "--format=%(refname)"}, originBranchRefs...)...)
	if err != nil {
		return "", err
	}
	have := strings.Fields(string(out))
	for _, ref := range originBranchRefs {
		if slices.Contains(have, ref) {
			return ref, nil
		}
	}
	return "", nil
}

// logLines reads "<commit time>\t<subject>" for the commits of refs, newest first.
func logLines(ctx context.Context, dir string, refs ...string) ([]logLine, error) {
	args := []string{"-c", "log.showSignature=false", "log", "--no-show-signature",
		"--max-count=" + strconv.Itoa(memdLogCommits), "--format=%ct%x09%s"}
	out, err := memdGit(ctx, dir, append(append(args, refs...), "--")...)
	if err != nil {
		return nil, err
	}
	var lines []logLine
	for _, line := range strings.Split(string(out), "\n") {
		ts, subject, ok := strings.Cut(line, "\t")
		at, err := strconv.ParseInt(ts, 10, 64)
		if ok && err == nil {
			lines = append(lines, logLine{at, subject})
		}
	}
	return lines, nil
}

type logLine struct {
	at      int64
	subject string
}

// gitHistory is what one checkout knows: the commit times of HEAD and origin's default branch,
// and when each pull request merged into that branch.
type gitHistory struct {
	repo    string // the project key, "host/owner/name" for a checkout with an origin
	commits []int64
	merged  map[int]int64
}

var (
	// The subjects of a squash merge and of a merge commit.
	squashSubjectRE = regexp.MustCompile(`\(#(\d+)\)$`)
	mergeSubjectRE  = regexp.MustCompile(`^Merge pull request #(\d+) `)
	// The subjects that take a merge back: a revert commit, and the merge of a revert branch.
	revertSubjectRE = regexp.MustCompile(`^Revert ".*?(?:\(#(\d+)\)|Merge pull request #(\d+) )`)
	revertBranchRE  = regexp.MustCompile(`^Merge pull request #\d+ from \S+?/revert-(\d+)-`)
)

// mergedPRs maps each pull request that the lines show merged, and not reverted since, to the
// time it merged.
func mergedPRs(lines []logLine) map[int]int64 {
	merged, reverted := map[int]int64{}, map[int]int64{}
	note := func(m map[int]int64, at int64, re *regexp.Regexp, subject string) {
		g := re.FindStringSubmatch(subject)
		if g == nil {
			return
		}
		if n, err := strconv.Atoi(strings.Join(g[1:], "")); err == nil && at > m[n] {
			m[n] = at
		}
	}
	for _, l := range lines {
		note(merged, l.at, squashSubjectRE, l.subject)
		note(merged, l.at, mergeSubjectRE, l.subject)
		note(reverted, l.at, revertSubjectRE, l.subject)
		note(reverted, l.at, revertBranchRE, l.subject)
	}
	for n, at := range reverted {
		if at >= merged[n] {
			delete(merged, n)
		}
	}
	return merged
}

// readHistory reads the log of the checkout at dir, when dir is a checkout of project. nil
// when it is not, or git fails or is too slow. Only origin's default branch says what merged:
// HEAD may be a feature branch, so without that branch nothing counts as merged.
func readHistory(db *sql.DB, project, dir string) *gitHistory {
	if dir == "" {
		return nil
	}
	repo := projectKey(dir)
	if !slices.Contains(projectKeys(db, project), repo) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), memdLogTimeout)
	defer cancel()
	branch, err := originBranch(ctx, dir)
	if err != nil {
		return nil
	}
	h := &gitHistory{repo: repo, merged: map[int]int64{}}
	refs := []string{"HEAD"}
	if branch != "" {
		lines, err := logLines(ctx, dir, branch)
		if err != nil {
			return nil
		}
		h.merged = mergedPRs(lines)
		refs = append(refs, branch)
	}
	// A repository with no commit yet has no HEAD to log: nothing happened in it.
	lines, err := logLines(ctx, dir, refs...)
	if err != nil {
		return h
	}
	for _, l := range lines {
		h.commits = append(h.commits, l.at)
	}
	return h
}

var (
	prURLRE = regexp.MustCompile(`(?i)https?://([^\s"'<>()]+?)/pull/(\d+)[^\s"'<>()]*`)
	// "owner/name#7" names a repository; "PR/#7" and "a/b #7" do not.
	prSlugRE  = regexp.MustCompile(`\b([A-Za-z0-9][\w.-]*/[\w.-]+)#(\d+)`)
	prNamedRE = regexp.MustCompile(`(?i)\b(?:PRs?|pull requests?)\s*#?\d+(?:\s*(?:,\s*and\b|,|\band\b|\bor\b|&|\+|/)\s*(?:PRs?\s*)?#?\d+)*`)
	prNumRE   = regexp.MustCompile(`\d+`)
	mergeRE   = regexp.MustCompile(`(?i)\bmerg(?:e|es|ed|ing)\b`)
	// A bare "#7" counts only beside a word about merging, and not as "gap #7" and the like.
	bareNumRE   = regexp.MustCompile(`(?:^|[\s(\[,:])#(\d+)\b`)
	notAPRRE    = regexp.MustCompile(`(?i)\b(?:gap|finding|item|step|idea|issue|ticket|task|lane|bug|row|phase|option|case|point|question|number|no\.?)s?\s*$`)
	prFieldName = regexp.MustCompile(`(?i)^(?:prs?|pull_?requests?)$`)
	// Text where the numbers cannot be trusted: another repository or forge, work undone or
	// redone, a part of a series, a range, or a number that counts something.
	unclearPRRE = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:repos?|repository|upstream|downstream|fork)\b`),
		regexp.MustCompile(`(?i)\b(?:revert(?:s|ed|ing)?|re-?land(?:s|ed|ing)?|re-?appl(?:y|ies|ied)|roll(?:s|ed|ing)?[ -]?back)\b`),
		regexp.MustCompile(`(?i)/(?:merge_requests|pull-requests)/\d`),
		regexp.MustCompile(`(?i)\b\d+\s+of\s+\d+\b`),
		regexp.MustCompile(`(?i)(?:\b(?:PRs?|pull requests?)\s*#?|#)\d+\s*(?:-|–|—|\.\.+|\bto\b|\bthrough\b|\bthru\b)\s*#?\d`),
		regexp.MustCompile(`(?i)\b(?:PRs?|pull requests?)\s*\d+\s*(?:/\s*\d|%|(?:business |working )?(?:days?|hours?|hrs?|weeks?|months?|minutes?|mins?|times?|files?|lines?|commits?|items?|tests?|reviews?|comments?|percent)\b)`),
	}
)

// prRefs returns the pull requests of repo that text names. unsure is true when they may not
// be all it means, or not this repository's: nothing should then be concluded from them.
func prRefs(text, repo string) (nums []int, unsure bool) {
	add := func(s string) {
		if n, err := strconv.Atoi(s); err == nil && !slices.Contains(nums, n) {
			nums = append(nums, n)
		}
	}
	text = prURLRE.ReplaceAllStringFunc(text, func(u string) string {
		m := prURLRE.FindStringSubmatch(u)
		if strings.EqualFold(m[1], repo) {
			add(m[2])
		} else {
			unsure = true
		}
		return " "
	})
	text = prSlugRE.ReplaceAllStringFunc(text, func(s string) string {
		m := prSlugRE.FindStringSubmatch(s)
		if strings.HasSuffix(strings.ToLower(repo), "/"+strings.ToLower(m[1])) {
			add(m[2])
		} else {
			unsure = true
		}
		return " "
	})
	for _, m := range prNamedRE.FindAllString(text, -1) {
		for _, n := range prNumRE.FindAllString(m, -1) {
			add(n)
		}
	}
	if mergeRE.MatchString(text) {
		for _, m := range bareNumRE.FindAllStringSubmatchIndex(text, -1) {
			if !notAPRRE.MatchString(text[:m[2]-1]) {
				add(text[m[2]:m[3]])
			}
		}
	}
	for _, re := range unclearPRRE {
		unsure = unsure || re.MatchString(text)
	}
	return nums, unsure
}

// itemRefs is prRefs over a to-do item: its name and field values read as one text, plus a
// "pr" field holding a bare number.
func itemRefs(task string, fields map[string]any, repo string) (nums []int, unsure bool) {
	parts := []string{task}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if k == "task" || k == "status" || fields[k] == nil {
			continue
		}
		v := wsStr(fields[k])
		if prFieldName.MatchString(k) {
			if n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(v), "#")); err == nil {
				v = "PR #" + strconv.Itoa(n)
			}
		}
		parts = append(parts, v)
	}
	return prRefs(strings.Join(parts, "\n"), repo)
}

// lazyHistory reads the log at most once, when first asked for.
func lazyHistory(db *sql.DB, project, dir string) func() *gitHistory {
	return sync.OnceValue(func() *gitHistory { return readHistory(db, project, dir) })
}

// markMerged marks the open items, and the lists whose own state, name only pull requests that
// have merged. The log is read only when one names a pull request.
func markMerged(history func() *gitHistory, lists map[string]*wsList) {
	done := func(task string, fields map[string]any) bool {
		// Without the repository's name a URL counts as unsure; this only asks whether
		// there is anything to look up.
		if n, f := itemRefs(task, fields, ""); len(n) == 0 && !f {
			return false
		}
		h := history()
		if h == nil {
			return false
		}
		nums, unsure := itemRefs(task, fields, h.repo)
		return len(nums) > 0 && !unsure && !slices.ContainsFunc(nums, func(n int) bool {
			_, ok := h.merged[n]
			return !ok
		})
	}
	for name, l := range lists {
		if name == wsFactsList || name == wsUserFactsList || name == wsHandoffList || l.closed {
			continue
		}
		l.merged = done("", l.state)
		for task, it := range l.items {
			if !it.closed && !wsClosedStatus(it.fields["status"]) {
				it.merged = done(task, it.fields)
			}
		}
	}
}

// handoffSince is the line a claimed handoff carries about what the checkout did after it was
// written: how many commits, and which of the pull requests it names have merged. "" when
// there is nothing to say.
func handoffSince(history func() *gitHistory, text string, written time.Time) string {
	h := history()
	if h == nil {
		return ""
	}
	after := written.Unix()
	commits := 0
	for _, at := range h.commits {
		if at > after {
			commits++
		}
	}
	if commits == 0 {
		return ""
	}
	var merged []string
	seen := map[int]bool{}
	for _, line := range strings.Split(text, "\n") {
		nums, unsure := prRefs(line, h.repo)
		if unsure {
			continue
		}
		for _, n := range nums {
			if at, ok := h.merged[n]; ok && at > after && !seen[n] {
				seen[n] = true
				merged = append(merged, "#"+strconv.Itoa(n))
			}
		}
	}
	out := fmt.Sprintf("Since it was written: %d commit%s here", commits, plural(commits))
	if len(merged) > sinceMaxPRs {
		merged = append(merged[:sinceMaxPRs], fmt.Sprintf("%d more", len(merged)-sinceMaxPRs))
	}
	if len(merged) > 0 {
		out += "; merged: " + strings.Join(merged, ", ")
	}
	return out + ". Check before acting on it."
}
