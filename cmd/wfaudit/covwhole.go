package main

import "strings"

// gateWholeStep judges where an awk gate sits in its step, from the whole step's
// commands. An awk that exits non-zero fails the step only when its status is
// the step's: the gate is a top-level command, unconditional, the last of the
// step, and the pipeline that feeds it is exactly `go tool cover -func=P`,
// optionally with one `grep '^total:'`, `grep total:` or `tail -1` (which keep
// the total line and nothing else). Every other shape is refused rather than
// listed: a gate in `$( )`, an if or while condition, behind `!`, in an && or
// || list, before another command, or after a filter that hides the total
// (grep -q/-v/-c, head, sed). A step with no awk exit is not judged here.
func gateWholeStep(segs []rawSeg) string {
	const shape = "an awk gate must be the last command of the step, unconditional, fed by exactly go tool cover -func=FILE (optionally then grep '^total:' or tail -1)"
	for i, s := range segs {
		if !awkExits(s.raw) {
			continue
		}
		if i != len(segs)-1 || (s.after != "" && s.after != ";") || s.cond || s.group || (s.before != "" && s.before != ";" && s.before != "|") {
			return shape + ": this one is conditional, listed with && or ||, in a group, or followed by another command"
		}
		// a gate nested in $( ) or backticks is read before the command that holds
		// it, which is then the last: it never reaches this point
		k := i
		for k > 0 && segs[k-1].after == "|" {
			k--
		}
		chain := segs[k:i]
		if len(chain) == 0 || len(chain) > 2 {
			return shape + ": it reads no go tool cover -func pipe, or through more than one filter"
		}
		for _, c := range chain {
			if c.cond || c.group {
				return shape + ": its pipeline is conditional or negated"
			}
		}
		if segs[k].before != ";" && segs[k].before != "" {
			return shape + ": its pipeline is listed with && or ||"
		}
		f := strings.Fields(chain[0].raw)
		if !(len(f) == 4 && f[0] == "go" && f[1] == "tool" && f[2] == "cover" && strings.HasPrefix(f[3], "-func=") ||
			len(f) == 5 && f[0] == "go" && f[1] == "tool" && f[2] == "cover" && f[3] == "-func") {
			return shape + ": it is not fed by go tool cover -func=FILE"
		}
		if len(chain) == 2 {
			switch strings.Join(strings.Fields(chain[1].raw), " ") {
			case "grep '^total:'", `grep "^total:"`, "grep total:", "tail -1", "tail -n 1":
			default:
				return shape + ": its filter (" + chain[1].raw + ") may hide the total line"
			}
		}
	}
	return ""
}
