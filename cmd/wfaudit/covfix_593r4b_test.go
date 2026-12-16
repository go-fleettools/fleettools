package main

import (
	"strings"
	"testing"
)

// The scanner and the allow-list are asserted on their exact answers, valid
// inputs and refused ones side by side: a guard that is deleted or inverted
// changes one of them.

func TestSkipParenAndScanDouble593r4b(t *testing.T) {
	for _, c := range []struct {
		s    string
		want int
	}{
		{`(a)`, 3}, {`(a (b) c)x`, 9}, {`(a 'b)' c)`, 10}, {`(a "b)" c)`, 10}, {`(a \) b)`, 8},
		{`(a 'b`, -1}, {`(a "b`, -1}, {`(a`, -1}, {`(a 'b) c)`, -1}, {`(a "b) c)`, -1},
	} {
		if got := skipParen(c.s, 0); got != c.want {
			t.Errorf("skipParen(%q) = %d, want %d", c.s, got, c.want)
		}
	}
	for _, c := range []struct {
		s   string
		end int
		dyn bool
	}{
		{`ab"`, 2, false}, {`a$b"`, 3, true}, {"a`b`c\"", 5, true}, {"a`b", -1, true},
		{"a`b\"", -1, true}, {`a$(b)c"`, 6, true}, {`a$(b "`, -1, true}, {`a$(b)`, -1, true},
		{`a${b}c"`, 6, true}, {`a${b`, -1, true}, {`a${b"`, -1, true}, {`a\"b"`, 4, false}, {`ab`, -1, false},
		{`a$`, -1, true},
	} {
		end, dyn := scanDouble(c.s, 0)
		if end != c.end || dyn != c.dyn {
			t.Errorf("scanDouble(%q) = %d,%v want %d,%v", c.s, end, dyn, c.end, c.dyn)
		}
	}
}

func TestLwordsReasons593r4b(t *testing.T) {
	for _, c := range []struct{ src, why string }{
		{`x 'a`, "a quote that does not close"},
		{`x "a`, "a quote that does not close"},
		{"x `a", "a backquote that does not close"},
		{`x $(a`, "a $( ) that does not close"},
		{`x ${a`, "a ${ } that does not close"},
		{`x <(a`, "a <( ) that does not close"},
		{`x \y`, "a backslash outside quotes"},
		{`x "a$(b"`, "a quote that does not close"},
	} {
		ws, why := lwords(c.src)
		if !strings.Contains(why, c.why) || ws != nil {
			t.Errorf("lwords(%q) = %v, %q; want %q", c.src, ws, why, c.why)
		}
	}
	for _, c := range []struct {
		src             string
		n               int
		last            string
		dyn, quoted, sg bool
	}{
		{"x `a b` y", 3, "y", false, false, false},
		{"x `a b`", 2, "`a b`", true, false, false},
		{`x $(a b)`, 2, "$(a b)", true, false, false},
		{`x ${a}`, 2, "${a}", true, false, false},
		{`x <(a)`, 2, "<(a)", true, false, false},
		{`x "a$b"`, 2, `"a$b"`, true, true, false},
		{`x "ab"`, 2, `"ab"`, false, true, false},
		{`x 'ab'`, 2, `'ab'`, false, true, true},
		{`x $'ab'`, 2, `$'ab'`, true, true, false},
		{`x *`, 2, `*`, true, false, false},
		{`x ?`, 2, `?`, true, false, false},
		{`[ a ]`, 3, `]`, false, false, false},
		{`x [a]`, 2, `[a]`, true, false, false},
	} {
		ws, why := lwords(c.src)
		if why != "" || len(ws) != c.n {
			t.Errorf("lwords(%q) = %d words, %q", c.src, len(ws), why)
			continue
		}
		w := ws[len(ws)-1]
		if w.src != c.last || w.dyn != c.dyn || w.quoted != c.quoted || w.single != c.sg {
			t.Errorf("lwords(%q) last = %+v, want src=%q dyn=%v quoted=%v single=%v", c.src, w, c.last, c.dyn, c.quoted, c.sg)
		}
	}
	if ws, _ := lwords("[ a ]"); ws[0].dyn || ws[0].src != "[" {
		t.Errorf("a lone [ is the test command, not a glob: %+v", ws[0])
	}
}

func TestCmdWords593r4b(t *testing.T) {
	seg := func(words, raw string) rawSeg {
		return rawSeg{words: strings.Fields(words), raw: raw}
	}
	for _, c := range []struct {
		name string
		s    rawSeg
		ok   bool
	}{
		{"plain", seg("grep -q x", "grep -q x"), true},
		{"keyword and assignment dropped", seg("grep x", "if A=1 grep x"), true},
		{"unclosed", seg("grep", "grep 'x"), false},
		{"nothing", rawSeg{raw: "grep x"}, false},
		{"empty raw", seg("grep", ""), false},
		{"dynamic command word", seg("grep", "$c x"), false},
		{"quoted command word", seg("grep", "'grep' x"), false},
		{"command word differs", seg("sed", "grep x"), false},
	} {
		ws, why := cmdWords(c.s)
		if c.name == "unclosed" && !strings.Contains(why, "quote") {
			t.Errorf("unclosed: why = %q", why)
		}
		if c.name == "nothing" && !strings.Contains(why, "command word") {
			t.Errorf("nothing: why = %q", why)
		}
		if (why == "") != c.ok || (c.ok && (len(ws) == 0 || ws[0].val != c.s.words[0])) || (!c.ok && ws != nil) {
			t.Errorf("%s: cmdWords = %v, %q; ok want %v", c.name, ws, why, c.ok)
		}
	}
}

func TestOptionOf593r4b(t *testing.T) {
	w := func(s string) lword {
		ws, why := lwords(s)
		if why != "" || len(ws) != 1 {
			t.Fatalf("lwords(%q): %v %q", s, ws, why)
		}
		return ws[0]
	}
	for _, c := range []struct {
		src      string
		opt      bool
		refusing bool
	}{
		{"-q", true, false}, {"q", false, false}, {"-", false, false}, {`-"$x"`, false, true},
		{`"$x"`, false, false}, {`'-q'`, false, true}, {`"-q"`, false, true}, {`'a'`, false, false},
	} {
		opt, why := optionOf(w(c.src))
		if opt != c.opt || (why != "") != c.refusing {
			t.Errorf("optionOf(%s) = %v, %q", c.src, opt, why)
		}
	}
}

func TestFilterShapeReasons593r4b(t *testing.T) {
	shape := func(src string) (int, bool, bool, string) {
		ws, why := lwords(src)
		if why != "" {
			t.Fatalf("lwords(%q): %q", src, why)
		}
		return filterShape(ws)
	}
	for _, c := range []struct {
		src   string
		files int
		begin bool
		why   string
	}{
		{`grep -q x`, 0, false, ""},
		{`grep -q x f g`, 2, false, ""},
		{`grep -e x f`, 1, false, ""},
		{`grep -e`, 0, false, "grep -e has no pattern"},
		{`grep -e x -e y`, 0, false, ""},
		{`grep -q`, 0, false, ""},
		{`grep -Z x`, 0, false, "grep option -Z is not one"},
		{`grep -r x`, 0, false, "grep option -r is not one"},
		{`sed -n 'p'`, 0, false, ""},
		{`sed -n 'p' f`, 1, false, ""},
		{`sed -e 'p' -e 'd' f`, 1, false, ""},
		{`sed -e`, 0, false, "sed -e has no program"},
		{`sed -n`, 0, false, "a sed with no program"},
		{`sed -e 'p'`, 0, false, ""},
		{`sed -f prog`, 0, false, "sed option -f is not one"},
		{`sed -i p f`, 0, false, "sed option -i is not one"},
		{`sed p`, 0, false, "not a single-quoted word"},
		{`sed 's/a/b/w x'`, 0, false, "a sed program the check does not understand"},
		{`awk '{print}'`, 0, false, ""},
		{`awk -F: '{print}' f`, 1, false, ""},
		{`awk -F`, 0, false, "awk -F has no value"},
		{`awk -v`, 0, false, "awk -v has no value"},
		{`awk -v x=1 '{print}' y=2 f`, 1, false, ""},
		{`awk -F: -vx=1 '{print}'`, 0, false, ""},
		{`awk -f p.awk`, 0, false, "awk option -f is not one"},
		{`awk -v-x '{print}'`, 0, false, "awk option -v-x is not one"},
		{`awk -x '{print}'`, 0, false, "awk option -x is not one"},
		{`awk`, 0, false, "an awk program is not a single-quoted word"},
		{`awk '{print}' f g`, 2, false, ""},
		{`awk 'BEGIN{x=1}'`, 0, true, ""},
		{`awk '{system("x")}'`, 0, false, "writes a file or runs a command"},
		{`cut -d: -f1`, 0, false, ""},
		{`cut -d: -f1 f`, 1, false, ""},
		{`cut -d`, 0, false, "cut -d has no value"},
		{`cut -s -n`, 0, false, ""},
		{`cut -x`, 0, false, "cut option -x is not one"},
		{`head -n 1`, 0, false, ""},
		{`head -n1 f`, 1, false, ""},
		{`head -5`, 0, false, ""},
		{`head -n`, 0, false, "head -n has no value"},
		{`tail -c`, 0, false, "tail -c has no value"},
		{`tail -f x`, 0, false, "tail option -f is not one"},
		{`bc -l f`, 1, false, ""},
		{`bc -x`, 0, false, "bc option -x is not one"},
		{`tr -d x`, 0, false, ""},
		{`tr -x y`, 0, false, "tr option -x is not one"},
		{`wc -l`, 0, false, "wc is not a filter"},
		{`grep -q x <f`, 0, false, "< redirection"},
		{`grep "-q" x`, 0, false, "a quoted word that reads as an option"},
		{`grep -e x ` + "`a`", 1, false, ""},
	} {
		files, begin, _, why := shape(c.src)
		if files != c.files || begin != c.begin || (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("filterShape(%q) = %d,%v,%q; want %d,%v,%q", c.src, files, begin, why, c.files, c.begin, c.why)
		}
	}
	if _, _, hs, _ := shape(`grep -q x <<< "$t"`); !hs {
		t.Errorf("a here-string is input")
	}
	if _, _, hs, _ := shape(`grep -q x`); hs {
		t.Errorf("no here-string")
	}
}

func TestCmpShapeReasons593r4b(t *testing.T) {
	for _, c := range []struct {
		src string
		ok  bool
	}{
		{`[ "$a" = b ]`, true}, {`[[ $a -eq 1 ]]`, true}, {`test $a -ge 1`, true}, {`[ $a != b ]`, true},
		{`[ $a = b`, false}, {`[ $a = b ] x`, false}, {`[ ]`, false}, {`[`, false},
		{`[ -f x ]`, false}, {`[ $a = b -a c ]`, false}, {`[ $a "=" b ]`, false}, {`[ $a $o b ]`, false},
		{`[ $a -foo b ]`, false}, {`[ $a = b <f ]`, false}, {`test $a = b <f`, false},
		{`test $a = b -a`, false}, {`test $a`, false},
	} {
		ws, why := lwords(c.src)
		if why != "" {
			t.Fatalf("lwords(%q): %q", c.src, why)
		}
		got := cmpShape(ws)
		if (got == "") != c.ok {
			t.Errorf("cmpShape(%q) = %q, ok want %v", c.src, got, c.ok)
		}
		if strings.Contains(c.src, "<f") && !strings.Contains(got, "< redirection") {
			t.Errorf("cmpShape(%q) = %q, want the redirection named", c.src, got)
		}
	}
}

func TestAwkStrip593r4b(t *testing.T) {
	for _, c := range []struct {
		p, code, why string
	}{
		{`{print "a"}`, "{print \x01}", ""},
		{`{print "/dev/stderr"}`, "{print \x03}", ""},
		{`{print "/dev/stdout"}`, "{print \x03}", ""},
		{`{print "/dev/null"}`, "{print \x03}", ""},
		{`/a/ {x}`, "\x02 {x}", ""},
		{`{x = 1 / 2 / 3}`, "{x = 1 / 2 / 3}", ""},
		{`{print /a/}`, "{print \x02}", ""},
		{"{x # c\ny}", "{x \ny}", ""},
		{`/[/]/ {x}`, "\x02 {x}", ""},
		{`/[^/]/ {x}`, "\x02 {x}", ""},
		{`/[]/]/ {x}`, "\x02 {x}", ""},
		{`/[\]/]/ {x}`, "\x02 {x}", ""},
		{`/a\/b/ {x}`, "\x02 {x}", ""},
		{"{print \"a\nb\"}", "", "runs over a line"},
		{"{print \"a\\\nb\"}", "", "runs over a line"},
		{`{print "a\"b"}`, "{print \x01}", ""},
		{`{print "a`, "", "does not close"},
		{`{print "a\`, "", "does not close"},
		{"/a\nb/", "", "runs over a line"},
		{`/a`, "", "does not close"},
		{`/[a/`, "", "does not close"},
		{`/a\`, "", "does not close"},
	} {
		code, why := awkStrip(c.p)
		if code != c.code || (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("awkStrip(%q) = %q, %q; want %q, %q", c.p, code, why, c.code, c.why)
		}
	}
}

func TestOnlyBegin593r4b(t *testing.T) {
	for _, c := range []struct {
		t    string
		want bool
	}{
		{"BEGIN{x}", true}, {"BEGIN {x}", true}, {"BEGIN{a}\nBEGIN{b}", true}, {"BEGIN{a};BEGIN{b}", true},
		{"BEGIN{a{b}c}", true}, {"", false}, {" ; ", false}, {"{x}", false}, {"END{x}", false},
		{"BEGINx{}", false}, {"BEGIN", false}, {"BEGIN ", false}, {"BEGIN x{}", false},
		{"BEGIN{x", false}, {"BEGIN{a{b}", false}, {"BEGIN{x} {y}", false}, {"BEGIN{x} END{y}", false},
		{"BEGIN{x} y", false}, {"xxxxx{a}", false}, {"ENDED{x}", false}, {"BEGIN{a} ENDED{b}", false},
	} {
		if got := onlyBegin(c.t); got != c.want {
			t.Errorf("onlyBegin(%q) = %v, want %v", c.t, got, c.want)
		}
	}
}

func TestSedProgramReasons593r4b(t *testing.T) {
	for _, c := range []struct{ p, why string }{
		{`1`, ""}, {`/a/`, ""}, {`1,3`, ""}, {`1!`, ""}, {``, ""}, {`;`, ""},
		{`/a`, "does not close"}, {`/a/,/b`, "does not close"}, {`s/a`, "does not close"}, {`s/a/b`, "does not close"},
		{`y/a/b`, "does not close"}, {`s/a/b/`, ""}, {`s/a/b/g`, ""}, {`s/a/b/g p`, ""}, {`s/a/b/g;p`, ""},
		{`{s/a/b/g}`, ""}, {`s/a/b/I;p`, ""}, {`s/a/b/2`, ""}, {`s/a/b/w x`, "flag w"},
		{`s/a/b/e`, "flag e"}, {`s/a/b/gx`, "flag x"}, {`s/a/b/g;w x`, "command w"},
		{`s/[/]/b/`, "bracket expression"}, {`s/a/b[/]/`, "flag ]"}, {`s/[^/]/b/`, "bracket expression"},
		{`s/[]/]/b/`, "bracket expression"}, {`s/\//b/`, ""}, {"s/a\nb/c/", "newline in a pattern"},
		{"s/a/b\nc/", ""}, {"/a\nb/p", "newline in a pattern"},
		{`s`, "unusual delimiter"}, {`s a b `, "unusual delimiter"}, {`s\a\b\`, "unusual delimiter"},
		{`sxaxbx`, "unusual delimiter"}, {`s,a,b,`, ""}, {`/a/Ip`, ""}, {`/a/Mp`, ""}, {`/a/,$p`, ""},
		{`1~2p`, ""}, {`2q5`, ""}, {`Q`, ""}, {`q 5`, ""}, {`a x`, "command a"}, {`1,/x/ w y`, "command w"},
		{`1p;2d`, ""}, {`$!N`, ""}, {`/a/ , /b/ p`, "command ,"},
	} {
		why := sedProgramWhy(c.p)
		if (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("sedProgramWhy(%q) = %q, want %q", c.p, why, c.why)
		}
	}
}

func TestAwkProgramReasons593r4b(t *testing.T) {
	for _, c := range []struct {
		p, why string
		begin  bool
	}{
		{`{print "a}`, "cannot read", false},
		{`{x = ENVIRON["A"]}`, "ENVIRON", false},
		{`{x = ARGV[1]}`, "ARGV/ARGC", false},
		{`{x = ARGC}`, "ARGV/ARGC", false},
		{`{"d" | getline}`, "(getline)", false},
		{`{system("d")}`, "(system)", false},
		{`{@x}`, "uses @", false},
		{`{x = a | b}`, "a pipe", false},
		{`{x = a || b}`, "", false},
		{`{x = a || b | c}`, "a pipe", false},
		{`{print > "f"}`, "print redirection", false},
		{`{print >> "f"}`, "print redirection", false},
		{`{print > "/dev/stderr"}`, "", false},
		{`{print >> "/dev/stderr"}`, "", false},
		{`{print > "/dev/stderr"; x}`, "", false},
		{"{print > \"/dev/stderr\"\nx}", "", false},
		{`{print > "/dev/stderr"}`, "", false},
		{`{print > "/dev/stderr" "x"}`, "print redirection", false},
		{`{print > "/dev/stderr" x}`, "print redirection", false},
		{`{print > x}`, "print redirection", false},
		{`{print >`, "print redirection", false},
		{`{print "/dev/stderr" > "f"}`, "print redirection", false},
		{`{print > "/dev/stderr"; print > "f"}`, "print redirection", false},
		{`{print > "/dev/stderr"} {print > "f"}`, "print redirection", false},
		{`{if (a > b) print}`, "", false},
		{`BEGIN{x}`, "", true},
		{`BEGIN{x} {y}`, "", false},
	} {
		why, begin := awkProgramWhy(c.p)
		if (c.why == "") != (why == "") || !strings.Contains(why, c.why) || (why == "" && begin != c.begin) {
			t.Errorf("awkProgramWhy(%q) = %q,%v; want %q,%v", c.p, why, begin, c.why, c.begin)
		}
	}
}

func TestSegCannotRead593r4b(t *testing.T) {
	bad := func(words, raw string) []rawSeg {
		return []rawSeg{{words: strings.Fields(words), raw: raw}}
	}
	for _, c := range []struct{ words, raw string }{
		{"sed", "sed 'p"}, {"awk", "awk '{print}' \"x"}, {"gawk", "gawk '{print}' \"x"},
	} {
		got := sideEffect(bad(c.words, c.raw))
		if !strings.Contains(got, "the check cannot read") {
			t.Errorf("sideEffect(%q) = %q", c.raw, got)
		}
	}
	if got := sideEffect(bad("sed -n -f x", "sed -n -f x")); !strings.Contains(got, "option -f") {
		t.Errorf("sideEffect(sed -f) = %q", got)
	}
	if got := sideEffect(bad("awk -f x", "awk -f x")); !strings.Contains(got, "-f") {
		t.Errorf("sideEffect(awk -f) = %q", got)
	}
	vars := map[string]bool{"t": true}
	for _, c := range []struct{ words, raw, want string }{
		{"[", "[ \"$t\" = 'x ]", "test the check cannot read"},
		{"test", "test $t = 'x", "test the check cannot read"},
		{"grep", "grep -q 'x", "the check cannot read"},
		{"awk", "awk '{x", "the check cannot read"},
		{"grep", "grep -Z x", "not a filter the check fully understands"},
		{"grep", "grep -q x f", "reads a file"},
	} {
		got := foreignCheck(bad(c.words, c.raw), vars)
		if !strings.Contains(got, c.want) {
			t.Errorf("foreignCheck(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}
