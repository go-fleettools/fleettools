package reviewledger

import "testing"

// mentionOnly: commands that NAME a gated tool but carry no literal review
// evidence (the evidence comes from a variable at run time). The name may be
// spelled by a glob; none of them may pass as "not the gated call".
var mentionOnly = []struct{ name, cmd string }{
	{"wrapper, glob program", `env ~/.local/bin/ghmerge* o/r 8 $F`},
	{"find -exec, glob name", `find ~/.local/bin -name 'ghmerge*' -exec {} o/r 8 $F \;`},
	{"xargs, substituted program", `echo ghmerge | xargs -I{} {} o/r 8 $F`},
	{"parallel into a shell", `echo ghmerge | parallel sh -c`},
	{"parallel, glob program", `parallel ~/.local/bin/ghmerge* o/r 8 $F ::: x`},
	{"parallel, substituted program", `echo ghmerge | parallel {} o/r 8 $F`},
}

func TestMentionWithoutLiteralEvidenceIsRefused(t *testing.T) {
	for _, c := range mentionOnly {
		if urls, _, err := ReviewURLs(c.cmd); err == nil {
			t.Errorf("%s: silent pass (urls %v): %q", c.name, urls, c.cmd)
		}
	}
}

// ordinaryMentions: five everyday uses of a gated tool's name (11 of the 24
// false refusals at d84955e). Each must stay allowed, one row apiece.
func TestOrdinaryMentionsAreAllowed(t *testing.T) {
	for _, c := range []struct{ name, cmd string }{
		{"git grep", `git grep -n ghmerge`},
		{"git log --grep", `git log --grep ghmerge`},
		{"man", `man ghmerge`},
		{"go version -m", `go version -m ~/.local/bin/ghmerge`},
		{"commit message", `git commit -m "ghmerge: refuse a copy of the tool"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, _, err := ReviewURLs(c.cmd); err != nil {
				t.Errorf("refused %q: %v", c.cmd, err)
			}
		})
	}
}

// parallelAfterAPlainCall: a second run through parallel after a judged call.
func TestParallelHiddenSecondRunIsRefused(t *testing.T) {
	const plain = `ghmerge o/r 7 --review ` + dynURL + `; `
	for _, c := range []string{
		`echo ghmerge | parallel sh -c`,
		`parallel ~/.local/bin/ghmerge* o/r 8 $F ::: x`,
		`echo ghmerge | parallel {} o/r 8 $F`,
	} {
		if urls, _, err := ReviewURLs(plain + c); err == nil {
			t.Errorf("silent pass (urls %v): %q", urls, c)
		}
	}
}

// encodedPayload: a payload decoded at run time and run by a shell, `source`
// or xargs, with neither a gated name nor evidence in the text. dynexec.go
// promises these are refused outright.
func TestEncodedPayloadRunIsRefusedWithoutEvidence(t *testing.T) {
	for _, c := range []string{
		`echo "$P" | base64 -d | sh`,
		`echo "$P" | base64 -d | bash -s`,
		`echo "$P" | base64 -d | xargs sh -c`,
		`echo "$P" | base64 -d | parallel sh -c`,
		`source <(echo "$P" | base64 -d)`,
		`. <(echo "$P" | base64 -d)`,
		`. /dev/stdin`,
	} {
		if urls, _, err := ReviewURLs(c); err == nil {
			t.Errorf("silent pass (urls %v): %q", urls, c)
		}
	}
}

// TestParseErrorRefusalInCalls pins the refusal in calls itself (not the one
// evidenceErr makes of the same input): calls must return an error for text
// that names a gated tool and does not parse, and none for text that does not.
func TestParseErrorRefusalInCalls(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("calls walked an unparsable command as if it had parsed: %v", r)
		}
	}()
	if _, err := calls(`ghmerge o/r 7 'unterminated`, 0, &budget{maxParsedBytes}); err == nil {
		t.Error("calls accepted an unparsable command that names a gated tool")
	}
	if cs, err := calls(`echo 'unterminated`, 0, &budget{maxParsedBytes}); err != nil || len(cs) != 0 {
		t.Errorf("an unparsable command that names no gated tool: %v %v", cs, err)
	}
}
