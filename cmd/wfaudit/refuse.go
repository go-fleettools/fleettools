package main

import (
	"strings"

	"go.yaml.in/yaml/v3"
)

// Refusals of wfaudit --fix that depend on where and how a job runs. The
// rewritten step is `env "$(go -C "${{ github.workspace }}/tools/x" tool -n p)"`:
// it needs bash, the triggering repository at the workspace, and the host path
// as the path the step sees.

// jobRefusal says why step, a step of job, may not be rewritten because of where
// and how its job runs, or "". On Windows the default shell is pwsh; a step's
// own shell: bash runs Git Bash there, where the rewritten command works
// (go-notebook/notebook runs it on windows-latest).
func jobRefusal(root, job, step *yaml.Node) string {
	if _, on := get(root, "on"); on != nil && mentionsWorkflowCall(on) {
		return "its workflow is reusable (on: workflow_call), where github.* belongs to the caller and the checkout reads the caller's repository"
	}
	if k, _ := get(job, "container"); k != nil {
		return "its job runs in a container:, where ${{ github.workspace }} is the host path and not the one the step sees"
	}
	if why := shellRefusal(defaultShell(root, job), "its job's default shell"); why != "" {
		return why
	}
	if _, ro := get(job, "runs-on"); ro != nil && !hasShell(root, job) && !stepBash(step) {
		if strings.Contains(strings.ToLower(text(ro)), "windows") {
			return "its job runs on Windows, whose default shell is pwsh, and the rewritten command is bash-only"
		}
	}
	if _, st := get(job, "strategy"); st != nil && !hasShell(root, job) && !stepBash(step) {
		if strings.Contains(strings.ToLower(text(st)), "windows") {
			return "its job's matrix includes Windows, whose default shell is pwsh, and the rewritten command is bash-only"
		}
	}
	return ""
}

// stepBash reports whether step sets shell: bash itself. Only bash counts:
// GitHub runs sh on non-Windows platforms only.
func stepBash(step *yaml.Node) bool {
	_, sh := get(step, "shell")
	sh = deref(sh) // `shell: *b` is the scalar it names
	if sh == nil {
		return false
	}
	w := strings.Fields(sh.Value)
	return len(w) > 0 && w[0] == "bash"
}

func mentionsWorkflowCall(on *yaml.Node) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == "workflow_call"
	case yaml.SequenceNode:
		for _, c := range on.Content {
			if c.Value == "workflow_call" {
				return true
			}
		}
	case yaml.MappingNode:
		k, _ := get(on, "workflow_call")
		return k != nil
	}
	return false
}

// defaultShell is defaults.run.shell of the job, else of the workflow, else "".
func defaultShell(root, job *yaml.Node) string {
	for _, n := range []*yaml.Node{job, root} {
		_, d := get(n, "defaults")
		_, r := get(d, "run")
		if _, s := get(r, "shell"); s != nil {
			return s.Value
		}
	}
	return ""
}

// hasShell reports whether a bash shell is set as the default.
func hasShell(root, job *yaml.Node) bool {
	return bashShell(defaultShell(root, job))
}

func bashShell(s string) bool {
	w := strings.Fields(s)
	return len(w) > 0 && (w[0] == "bash" || w[0] == "sh")
}

// shellRefusal is non-empty for a shell that is set and is not bash or sh.
func shellRefusal(s, what string) string {
	if s == "" || bashShell(s) {
		return ""
	}
	return what + " is " + s + ", and the rewritten command is bash-only"
}

// stepRefusal says why this one step (a checkout before it, or the step itself)
// cannot take the rewrite, or "".
func checkoutRefusal(st *yaml.Node) string {
	if _, c := get(st, "if"); c != nil {
		return "its job's checkout has an if:, so it may be skipped"
	}
	_, with := get(st, "with")
	if k, _ := get(with, "<<"); k != nil {
		return "its job's checkout takes with: from a merge key (<<:), which wfaudit does not resolve"
	}
	for _, key := range []string{"sparse-checkout", "sparse-checkout-cone-mode"} {
		if k, _ := get(with, key); k != nil {
			return "its job's checkout uses " + key + ", so tools/ may be missing from the tree"
		}
	}
	if _, v := get(with, "path"); v != nil {
		return "its job's checkout uses path: " + v.Value + ", so the repository is not at the workspace root"
	}
	if _, v := get(with, "repository"); v != nil {
		return "its job's checkout reads another repository"
	}
	if _, v := get(with, "ref"); v != nil {
		r := strings.Join(strings.Fields(v.Value), "")
		if r != "${{github.sha}}" && r != "${{github.ref}}" {
			return "its job's checkout ref is " + v.Value + ", not the triggering commit"
		}
	}
	return ""
}

// gitMoves reports whether a shell script moves the tree off the checked-out
// commit: git checkout, switch, worktree, or reset --hard, found by reading the
// words of each simple command, so `git -c k=v checkout x` is seen.
func gitMoves(script string) bool {
	for _, seg := range goRunSplitRE.Split(strings.ReplaceAll(script, "\n", ";"), -1) {
		w := strings.Fields(seg)
		for i := 0; i < len(w); i++ {
			if w[i] != "git" {
				continue
			}
			j := i + 1
			for j < len(w) && strings.HasPrefix(w[j], "-") {
				switch w[j] {
				case "-c", "-C", "--git-dir", "--work-tree", "--namespace", "--exec-path":
					j++
				}
				j++
			}
			if j >= len(w) {
				break
			}
			switch w[j] {
			case "checkout", "switch", "worktree":
				return true
			case "reset":
				for _, a := range w[j+1:] {
					if a == "--hard" {
						return true
					}
				}
			}
		}
	}
	return false
}
