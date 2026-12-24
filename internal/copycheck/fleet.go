package copycheck

// Fleet mode: the same engine turned on OUR repositories, to find what was
// written twice. Two passes, because each is blind where the other sees:
//
//   - copy: winnowing (Schleimer, Wilkerson, Aiken, SIGMOD 2003) over the
//     shape stream, with identifiers replaced by one name (§2.1; §5.2 reports
//     that doing so and raising k works for renamed code), and over numeric
//     tables. It finds text that was copied, renamed or not.
//   - functional: see anchors.go. It finds the same capability written with
//     different code, and only ever proposes a CANDIDATE.

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// FleetRepo is one directory to compare. Shadow marks a reference tree (the
// standard library, x/crypto): it is compared with the fleet, never with
// another shadow tree.
type FleetRepo struct {
	Name   string `json:"name"`
	Dir    string `json:"dir"`
	Shadow bool   `json:"shadow,omitempty"`
}

// FleetLimits bound what one repository may make the program read.
type FleetLimits struct {
	Files     int
	FileBytes int64
	RepoBytes int64
	// PairHits bounds the fingerprint pairs one file may raise against the
	// others: repetitive text raises them by the square of its size.
	PairHits int
}

// DefaultFleetLimits are far above any repository of ours.
func DefaultFleetLimits() FleetLimits {
	return FleetLimits{Files: 20000, FileBytes: 4 << 20, RepoBytes: 256 << 20, PairHits: 2 << 20}
}

// FleetOptions are what CompareFleet needs.
type FleetOptions struct {
	Repos  []FleetRepo
	Limits FleetLimits

	ShapeK, ShapeW, MinTokens int
	MinSim                    float64
	// MaxSpread: an anchor shared by more packages than this makes no cluster
	// and is listed as omitted.
	MaxSpread int
	// MinScore is the weight a candidate cluster needs to be reported.
	MinScore float64
}

// DefaultFleetOptions returns the tuned values (without repositories).
func DefaultFleetOptions() FleetOptions {
	return FleetOptions{Limits: DefaultFleetLimits(), ShapeK: 17, ShapeW: 6, MinTokens: 100, MinSim: 0.5, MaxSpread: 16, MinScore: 1}
}

// DupLocation is one place where a duplicated block or piece of evidence is.
type DupLocation struct {
	Repo  string `json:"repo"`
	File  string `json:"file"`
	Start int    `json:"start_line"`
	End   int    `json:"end_line,omitempty"`
}

// DupBlock is a block of text shared by at least two different repositories.
type DupBlock struct {
	Kind       string        `json:"kind"` // "code" or "table"
	Test       bool          `json:"test,omitempty"`
	Tokens     int           `json:"tokens,omitempty"`
	Numbers    int           `json:"numbers,omitempty"`
	Similarity float64       `json:"similarity,omitempty"`
	Locations  []DupLocation `json:"locations"`
}

// Unread is a repository about which nothing can be said.
type Unread struct {
	Repo   string `json:"repo"`
	Reason string `json:"reason"`
}

// ReadRepo records what was read of one repository.
type ReadRepo struct {
	Repo      string `json:"repo"`
	Files     int    `json:"files"`
	TestFiles int    `json:"test_files"`
	Generated int    `json:"generated_skipped"`
}

// FleetReport is the whole answer of fleet mode.
type FleetReport struct {
	Note       string     `json:"note"`
	Read       []ReadRepo `json:"read"`
	Unread     []Unread   `json:"unread"`
	Copies     []DupBlock `json:"copies"`
	Candidates []Cluster  `json:"functional_candidates"`
	// Omitted: anchors too widely shared to be clustered.
	Omitted []string `json:"omitted_anchors"`
	// Weak counts the groups of shared anchors under the score a candidate
	// needs.
	Weak int `json:"groups_below_min_score"`
}

// CandidateNote is printed with every functional result.
const CandidateNote = "functional clusters are CANDIDATES, never verdicts: shared anchors say two packages deal with the same thing, not that either is redundant"

type fleetFile struct {
	repo int
	rel  string
	src  []byte
	test bool
}

// isGenerated applies the Go convention (ast.IsGenerated): the header comment
// before the package clause. A header that only appears in a string is not one.
func isGenerated(src []byte) bool {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.PackageClauseOnly|parser.ParseComments)
	return err == nil && ast.IsGenerated(f)
}

// statRoot is a variable so that a test can fail it: nothing on disk makes it
// fail once EvalSymlinks has succeeded, short of a race.
var statRoot = os.Stat

func readFleetRepo(i int, r FleetRepo, lim FleetLimits) ([]*fleetFile, ReadRepo, error) {
	st := ReadRepo{Repo: r.Name}
	var out []*fleetFile
	var total int64
	root, err := filepath.EvalSymlinks(r.Dir)
	if err != nil {
		return nil, st, err
	}
	info, err := statRoot(root)
	if err != nil {
		return nil, st, err
	}
	if !info.IsDir() {
		return nil, st, errors.New("not a directory")
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// WalkDir does not follow it: what is behind a linked directory
			// would be missing without a word.
			if to, err := os.Stat(p); err != nil || to.IsDir() {
				return fmt.Errorf("%s is a linked or broken directory, not read", p[len(root)+1:])
			}
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is a link or a special file, not read", p[len(root)+1:])
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if fi.Size() > lim.FileBytes {
			return fmt.Errorf("%s is %d bytes, over the %d limit", rel, fi.Size(), lim.FileBytes)
		}
		if total += fi.Size(); total > lim.RepoBytes {
			return fmt.Errorf("over %d bytes of Go source", lim.RepoBytes)
		}
		if len(out) >= lim.Files {
			return fmt.Errorf("over %d Go files", lim.Files)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if isGenerated(b) {
			st.Generated++
			return nil
		}
		test := strings.HasSuffix(name, "_test.go")
		if test {
			st.TestFiles++
		}
		st.Files++
		out = append(out, &fleetFile{repo: i, rel: rel, src: b, test: test})
		return nil
	})
	if err != nil {
		return nil, st, err
	}
	if st.Files == st.TestFiles {
		return nil, st, errors.New("no Go source file: an empty population is not a clean one")
	}
	return out, st, nil
}

var goKept = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Fields("append cap clear close complex copy delete imag len make max min new panic print println real recover true false nil iota any error string rune int int8 int16 int32 int64 uint uint8 uint16 uint32 uint64 uintptr byte bool float32 float64") {
		m[s] = true
	}
	return m
}()

// abstractIdents replaces every name we choose by one name, so that renaming
// cannot hide a copy. Keywords, predeclared names and what follows a `.` (the
// method or library function called) are kept: they are what the code does.
func abstractIdents(toks []Token) []Token {
	out := make([]Token, len(toks))
	for i, t := range toks {
		if t.Kind == KIdent && !token.IsKeyword(t.Text) && !goKept[t.Text] &&
			!(i > 0 && toks[i-1].Text == ".") {
			t.Text = "v"
		}
		out[i] = t
	}
	return out
}

func fleetShape(name string, src []byte, k, w int) *ShapeFile {
	toks := Lex(src)
	// Drop the header (package clause and imports): every file has one.
	for i, t := range toks {
		if t.Kind == KIdent && (t.Text == "func" || t.Text == "type" || t.Text == "var" || t.Text == "const") {
			toks = toks[i:]
			break
		}
	}
	st := Shape(abstractIdents(toks))
	seq := make([]string, len(st))
	for i, t := range st {
		seq[i] = t.Text
	}
	return &ShapeFile{Path: name, Toks: st, FPs: Winnow(seq, k, w, lowEntropy)}
}

func (o FleetOptions) validate() error {
	switch {
	case o.ShapeK < 4 || o.ShapeW < 1:
		return errors.New("window sizes out of range")
	case o.MinTokens < o.ShapeK+o.ShapeW-1:
		return fmt.Errorf("minimum block %d is below k+w-1=%d", o.MinTokens, o.ShapeK+o.ShapeW-1)
	case o.MinSim <= 0 || o.MinSim > 1:
		return errors.New("similarity must be in (0,1]")
	case o.MaxSpread < 2:
		return errors.New("max spread must be at least 2")
	}
	n := 0
	seen := map[string]bool{}
	for _, r := range o.Repos {
		if seen[r.Name] || r.Name == "" {
			return fmt.Errorf("repository name %q is empty or repeated", r.Name)
		}
		seen[r.Name] = true
		if !r.Shadow {
			n++
		}
	}
	if n < 1 || len(o.Repos) < 2 {
		return errors.New("need two trees to compare, at least one of them a repository")
	}
	return nil
}

// CompareFleet runs both passes. Repositories that cannot be read are listed in
// Unread; the caller must not call the result clean when it is not empty.
func CompareFleet(o FleetOptions) (*FleetReport, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	rep := &FleetReport{Note: CandidateNote, Read: []ReadRepo{}, Unread: []Unread{}}
	var files []*fleetFile
	var facts []*pkgFacts
	for i, r := range o.Repos {
		fsr, st, err := readFleetRepo(i, r, o.Limits)
		var pf []*pkgFacts
		if err == nil {
			pf, err = extractFacts(i, fsr)
		}
		if err != nil {
			rep.Unread = append(rep.Unread, Unread{r.Name, err.Error()})
			continue
		}
		rep.Read = append(rep.Read, st)
		files = append(files, fsr...)
		facts = append(facts, pf...)
	}
	var skipped []Unread
	rep.Copies, skipped = copyPass(o, files)
	rep.Unread = append(rep.Unread, skipped...)
	rep.Candidates, rep.Omitted, rep.Weak = functionalPass(o, facts)
	return rep, nil
}

// copyPass returns the blocks, and the files it could not compare.
func copyPass(o FleetOptions, files []*fleetFile) ([]DupBlock, []Unread) {
	const tableK = 8 // as in the gate
	sf := make([]*ShapeFile, len(files))
	tf := make([]*TableFile, len(files))
	for i, f := range files {
		id := strconv.Itoa(i)
		sf[i] = fleetShape(id, f.src, o.ShapeK, o.ShapeW)
		tf[i] = NewTableFile(id, f.src, tableK, 4)
	}
	six, tix := NewShapeIndex(sf, o.ShapeK), NewTableIndex(tf, tableK)
	byID := func(id string) int {
		i, _ := strconv.Atoi(id) // our own spelling, above
		return i
	}
	// wanted: each unordered pair of repositories once, never two shadows.
	wanted := func(a, b *fleetFile) bool {
		return a.repo < b.repo && !(o.Repos[a.repo].Shadow && o.Repos[b.repo].Shadow)
	}
	loc := func(f *fleetFile, s, e int) DupLocation {
		return DupLocation{o.Repos[f.repo].Name, f.rel, s, e}
	}
	var pairs []DupBlock
	var skipped []Unread
	for i, ref := range files {
		per, n := map[int][]hit{}, 0
		for _, fp := range sf[i].FPs {
			if n > o.Limits.PairHits {
				break
			}
			// Every holder is compared, however many there are: what that
			// costs is bounded by PairHits, which is said, never skipped.
			for _, l := range six.by[fp.Hash] {
				if !wanted(files[l.file], ref) {
					continue
				}
				per[l.file] = append(per[l.file], hit{sf[l.file].FPs[l.idx].Pos, fp.Pos})
				n++
			}
		}
		tables := 0
		for _, fps := range tf[i].fps {
			for _, fp := range fps {
				tables += len(tix.by[fp.Hash])
			}
		}
		if n > o.Limits.PairHits || tables > o.Limits.PairHits {
			skipped = append(skipped, Unread{o.Repos[ref.repo].Name, fmt.Sprintf("%s is too repetitive to compare: over %d fingerprint pairs", ref.rel, o.Limits.PairHits)})
			continue
		}
		for j, hits := range per {
			for _, ch := range chains(hits, 40, 24) {
				m, ok := six.block(sf[j], sf[i], ch, o.MinTokens, o.MinSim)
				if !ok {
					continue
				}
				our := files[j]
				pairs = append(pairs, DupBlock{Kind: "code", Test: our.test || ref.test, Tokens: m.Tokens, Similarity: m.Similarity,
					Locations: []DupLocation{loc(our, m.OurStart, m.OurEnd), loc(ref, m.RefStart, m.RefEnd)}})
			}
		}
		for _, m := range tix.Match(tf[i], 16, 4) {
			our := files[byID(m.OurFile)]
			if !wanted(our, ref) {
				continue
			}
			pairs = append(pairs, DupBlock{Kind: "table", Test: our.test || ref.test, Numbers: m.Len,
				Locations: []DupLocation{loc(our, m.OurStart, m.OurEnd), loc(ref, m.RefStart, m.RefEnd)}})
		}
	}
	sortPairs(pairs)
	return mergeBlocks(pairs), skipped
}

// sortPairs orders the pairs before they are merged: the chains they come from
// are taken out of maps.
func sortPairs(pairs []DupBlock) {
	sort.Slice(pairs, func(a, b int) bool {
		x, y := pairs[a], pairs[b]
		for i := range x.Locations {
			if x.Locations[i] != y.Locations[i] {
				return lessLoc(x.Locations[i], y.Locations[i])
			}
		}
		return x.Tokens > y.Tokens
	})
}

// sameBlock: the same file, and at least half of the shorter range in common.
func sameBlock(a, b DupLocation) bool {
	if a.Repo != b.Repo || a.File != b.File {
		return false
	}
	n := overlap(Location{a.File, a.Start, a.End}, Location{b.File, b.Start, b.End})
	return 2*n >= min(a.End-a.Start+1, b.End-b.Start+1)
}

func lessLoc(a, b DupLocation) bool {
	if a.Repo != b.Repo {
		return a.Repo < b.Repo
	}
	if a.File != b.File {
		return a.File < b.File
	}
	if a.Start != b.Start {
		return a.Start < b.Start
	}
	return a.End < b.End
}

// mergeBlocks joins the pairs that share an end, so that a block present in
// five repositories is one finding and not ten.
func mergeBlocks(pairs []DupBlock) []DupBlock {
	parent := make([]int, len(pairs))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	type end struct {
		l DupLocation
		p int
	}
	byFile := map[string][]end{}
	for i, p := range pairs {
		for _, l := range p.Locations {
			key := p.Kind + "\x00" + l.Repo + "\x00" + l.File
			known := false
			for _, e := range byFile[key] {
				if sameBlock(e.l, l) {
					parent[find(i)] = find(e.p)
					known = known || e.l == l
				}
			}
			// One end per place: a block held by many files has as many
			// pairs ending at the same lines.
			if !known {
				byFile[key] = append(byFile[key], end{l, i})
			}
		}
	}
	groups := map[int]*DupBlock{}
	for i, p := range pairs {
		r := find(i)
		g := groups[r]
		if g == nil {
			q := p
			q.Locations = nil
			g = &q
			groups[r] = g
		}
		g.Test = g.Test && p.Test
		g.Tokens = max(g.Tokens, p.Tokens)
		g.Numbers = max(g.Numbers, p.Numbers)
		g.Similarity = max(g.Similarity, p.Similarity)
		g.Locations = append(g.Locations, p.Locations...)
	}
	out := []DupBlock{}
	for _, g := range groups {
		sort.Slice(g.Locations, func(a, b int) bool { return lessLoc(g.Locations[a], g.Locations[b]) })
		var ls []DupLocation
		for _, l := range g.Locations {
			if n := len(ls); n > 0 && ls[n-1].Repo == l.Repo && ls[n-1].File == l.File && l.Start <= ls[n-1].End {
				ls[n-1].End = max(ls[n-1].End, l.End)
				continue
			}
			ls = append(ls, l)
		}
		g.Locations = ls
		out = append(out, *g)
	}
	sort.Slice(out, func(a, b int) bool {
		x, y := out[a], out[b]
		if x.Test != y.Test {
			return !x.Test
		}
		if x.Tokens+x.Numbers != y.Tokens+y.Numbers {
			return x.Tokens+x.Numbers > y.Tokens+y.Numbers
		}
		for i := 0; i < len(x.Locations) && i < len(y.Locations); i++ {
			if x.Locations[i] != y.Locations[i] {
				return lessLoc(x.Locations[i], y.Locations[i])
			}
		}
		if len(x.Locations) != len(y.Locations) {
			return len(x.Locations) < len(y.Locations)
		}
		return x.Kind < y.Kind
	})
	return out
}
