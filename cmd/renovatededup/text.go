package main

import (
	"fmt"
	"strings"

	"github.com/go-fleettools/fleettools/internal/renovatecfg"
)

// branch is the one branch this command ever creates. A repository that
// already has it (an open PR, or one closed or merged and left behind) is
// skipped, so a second run never opens a second PR.
const branch = "renovate-dedup-preset"

const prTitle = "Remove the Renovate preset that the organisation already inherits"

// prText returns the commit message and the pull request body. Both are
// English, name the cause and say what stays; neither refers to an issue.
func prText(org string, in renovatecfg.Inherited, path string, kind renovatecfg.Kind, removed []string) (commit, body string) {
	var list strings.Builder
	for _, r := range removed {
		fmt.Fprintf(&list, "- `%s`\n", r)
	}
	what := "Only the duplicate entry is removed from `extends`; every other setting in the file is unchanged."
	if kind == renovatecfg.Stub {
		what = "That entry was the only setting in the file, so the file now holds no preset of its own. " +
			"The file itself is kept on purpose: Renovate's `requireConfig` defaults to `required`, " +
			"and a repository without a configuration file is skipped."
	}
	body = fmt.Sprintf(`The self-hosted Renovate configuration of %[1]s sets `+"`inheritConfig`"+`, so Renovate merges `+"`%[2]s`"+` (`+"`%[3]s`"+`) into every repository of the organisation before it reads the repository's own configuration.

`+"`%[4]s`"+` also lists that preset in `+"`extends`"+`:

%[5]s
Renovate therefore applies the same preset a second time: every custom manager it defines is registered twice, and the Dependency Dashboard shows doubled counts such as `+"`regex (4)`"+` where `+"`regex (2)`"+` is expected.

This change removes the duplicate. The preset is still applied once, through the organisation-level inheritance, before anything in this file. No other entry of `+"`extends`"+` comes before the removed one, so nothing here was applied ahead of it and could have been overridden by it: the order in which settings win is unchanged, and the effective configuration of this repository does not change apart from no longer being applied twice.

%[6]s
`, org, in.Repo, in.File, path, list.String(), what)
	commit = prTitle + "\n\n" + strings.ReplaceAll(strings.TrimRight(body, "\n"), "`", "") + "\n"
	return commit, body
}

// miniDiff shows what an edit changed: the lines between the common head and
// the common tail of the two texts, with two lines of context on each side.
func miniDiff(path, before, after string) string {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	from := max(p-2, 0)
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", path, path)
	for _, l := range a[from:p] {
		fmt.Fprintf(&out, " %s\n", l)
	}
	for _, l := range a[p : len(a)-s] {
		fmt.Fprintf(&out, "-%s\n", l)
	}
	for _, l := range b[p : len(b)-s] {
		fmt.Fprintf(&out, "+%s\n", l)
	}
	for _, l := range a[len(a)-s : min(len(a), len(a)-s+2)] {
		fmt.Fprintf(&out, " %s\n", l)
	}
	return out.String()
}
