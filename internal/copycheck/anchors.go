package copycheck

// The functional pass: what two implementations of one thing still share after
// a rewrite. They cite the same specification, carry the same object
// identifiers, magic numbers and tables, export the same shape of API, and name
// their functions after the same algorithm. None of it proves redundancy, so
// the result is a CANDIDATE cluster with its evidence.

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"hash/fnv"
	"math/bits"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Evidence kinds and their weights.
var anchorWeight = map[string]float64{
	"table": 6, "shadow": 4, "api": 4, "oid": 3, "magic": 3, "algorithm": 2, "spec": 1,
}

// Anchor is one thing several packages share.
type Anchor struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// Member is one package of a candidate cluster, with where the evidence is.
type Member struct {
	Repo     string        `json:"repo"`
	Package  string        `json:"package"`
	Evidence []DupLocation `json:"evidence"`
}

// Cluster is a CANDIDATE: packages that share all the listed anchors.
type Cluster struct {
	Score   float64  `json:"score"`
	Anchors []Anchor `json:"anchors"`
	Members []Member `json:"members"`
}

type pkgFacts struct {
	repo int
	dir  string
	seen map[Anchor]DupLocation // first place each anchor was met (Repo unset)
}

func (p *pkgFacts) add(kind, value, file string, line int) {
	a := Anchor{kind, value}
	if old, ok := p.seen[a]; !ok || file < old.File || (file == old.File && line < old.Start) {
		p.seen[a] = DupLocation{File: file, Start: line}
	}
}

var (
	rfcRe  = regexp.MustCompile(`\bRFC[ -]?(\d{3,5})\b`)
	isoRe  = regexp.MustCompile(`\bISO(?:/IEC)?[ -](\d{3,5}(?:-\d{1,2})?)\b`)
	fipsRe = regexp.MustCompile(`\bFIPS(?: PUB)?[ -](\d{2,3}(?:-\d)?)\b`)
	nistRe = regexp.MustCompile(`\bSP[ -](800-\d{1,3}[A-Z]?)\b`)
	ituRe  = regexp.MustCompile(`\b([XTH]\.\d{3})\b`)
	oidRe  = regexp.MustCompile(`\d+(?:\.\d+)+`)
)

// specAnchors returns the specifications a text cites.
func specAnchors(s string) []string {
	var out []string
	for _, p := range []struct {
		re     *regexp.Regexp
		prefix string
	}{{rfcRe, "RFC "}, {isoRe, "ISO "}, {fipsRe, "FIPS "}, {nistRe, "NIST SP "}, {ituRe, "ITU "}} {
		for _, m := range p.re.FindAllStringSubmatch(s, -1) {
			out = append(out, p.prefix+m[1])
		}
	}
	return out
}

// oidAnchors returns the dotted object identifiers a text holds: at least five
// arcs under a root that exists, so that version numbers and addresses are not.
func oidAnchors(s string) []string {
	var out []string
	for _, m := range oidRe.FindAllString(s, -1) {
		if strings.Count(m, ".") >= 4 && (strings.HasPrefix(m, "1.") || strings.HasPrefix(m, "2.") || strings.HasPrefix(m, "0.")) {
			out = append(out, m)
		}
	}
	return out
}

// derOID decodes the content octets of a DER OID (X.690 §8.19), for the OIDs
// spelled as byte arrays. ok is false for anything that does not start with one
// of the arcs real identifiers use.
func derOID(b []byte) (string, bool) {
	if len(b) >= 2 && b[0] == 0x06 && int(b[1]) == len(b)-2 {
		b = b[2:]
	}
	if len(b) < 3 || (b[0] != 0x2a && b[0] != 0x2b && b[0] != 0x55 && b[0] != 0x60) || b[len(b)-1]&0x80 != 0 {
		return "", false
	}
	first := int(b[0])
	out := []string{strconv.Itoa(first / 40), strconv.Itoa(first % 40)}
	var v uint64
	for _, c := range b[1:] {
		if v > 1<<50 {
			return "", false
		}
		v = v<<7 | uint64(c&0x7f)
		if c&0x80 == 0 {
			out = append(out, strconv.FormatUint(v, 10))
			v = 0
		}
	}
	if len(out) < 4 {
		return "", false
	}
	return strings.Join(out, "."), true
}

// isMagic keeps the numbers that identify a format or an algorithm: at least 24
// significant bits, and neither a mask, a near power of two nor a repeated byte.
func isMagic(v uint64) bool {
	if v < 1<<23 || bits.OnesCount64(v) < 5 || bits.OnesCount64(v+1) < 5 {
		return false
	}
	if bits.OnesCount64(^v) < 5 || (v <= 0xffffffff && bits.OnesCount32(^uint32(v)) < 5) {
		return false
	}
	lo := v & 0xff
	for x := v; x != 0; x >>= 8 {
		if x&0xff != lo {
			return true
		}
	}
	return false
}

// algorithms are names that say what a function does however it is written.
// They are matched against function names, lower-cased without underscores.
var algorithms = []struct {
	name string
	re   *regexp.Regexp
}{
	{"rc2", regexp.MustCompile(`rc2`)},
	{"rc4", regexp.MustCompile(`rc4`)},
	{"des/3des", regexp.MustCompile(`tripledes|3des|des3|descbc`)},
	{"aes-cbc", regexp.MustCompile(`(?:de|en)cryptcbc|cbc(?:de|en)crypt|aescbc`)},
	{"gcm", regexp.MustCompile(`aesgcm|gcm(?:seal|open|de|en)`)},
	{"ccm", regexp.MustCompile(`aesccm|ccm(?:seal|open|de|en)|newccm`)},
	{"xts", regexp.MustCompile(`xts(?:de|en)|newxts|aesxts`)},
	{"key-wrap", regexp.MustCompile(`keywrap|keyunwrap|aeswrap|aesunwrap|wrapkey|unwrapkey`)},
	{"pbkdf", regexp.MustCompile(`pbkdf|pkcs12kdf|pkcs12derive`)},
	{"hkdf/concat-kdf", regexp.MustCompile(`hkdf|concatkdf|x963`)},
	{"cmac", regexp.MustCompile(`cmac`)},
	{"pkcs7-padding", regexp.MustCompile(`^(?:un)?pad$|pkcs[57](?:un)?pad|(?:un)?padpkcs|pkcs[57]padding`)},
	{"der/asn1-encoding", regexp.MustCompile(`^(?:der|asn1|ber)(?:encode|decode|len|length|seq|sequence|int|integer|tlv|read|parse|wrap|oid|set|octet|bitstring)|(?:encode|parse|read|append|marshal)(?:der|asn1|ber|tlv|oid)|berto`)},
	{"pem", regexp.MustCompile(`(?:encode|decode|parse)pem|pem(?:encode|decode|block)`)},
	{"crc", regexp.MustCompile(`crc(?:16|32|64)`)},
	{"utf16/bmpstring", regexp.MustCompile(`utf16(?:le|be)|bmpstring|(?:de|en)codeutf16`)},
	{"certificate-chain", regexp.MustCompile(`verifychain|buildchain|chainbuild`)},
	{"ocsp", regexp.MustCompile(`ocsp(?:request|response|parse|check)`)},
}

func typeString(fset *token.FileSet, e ast.Expr) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, e)
	return b.String()
}

func fieldTypes(fset *token.FileSet, fl *ast.FieldList) []string {
	var out []string
	if fl == nil {
		return nil
	}
	for _, f := range fl.List {
		t := typeString(fset, f.Type)
		for range max(1, len(f.Names)) {
			out = append(out, t)
		}
	}
	return out
}

// apiAnchor is an exported function's name and normalised signature. Methods
// and signatures that say nothing are left out: `New() error` is no capability.
func apiAnchor(fset *token.FileSet, fd *ast.FuncDecl) (string, bool) {
	if !fd.Name.IsExported() || fd.Recv != nil {
		return "", false
	}
	in, out := fieldTypes(fset, fd.Type.Params), fieldTypes(fset, fd.Type.Results)
	if len(in) == 0 || len(in)+len(out) < 3 {
		return "", false
	}
	return strings.ToLower(fd.Name.Name) + "(" + strings.Join(in, ",") + ")(" + strings.Join(out, ",") + ")", true
}

func byteLiteral(cl *ast.CompositeLit) ([]byte, bool) {
	at, ok := cl.Type.(*ast.ArrayType)
	if !ok {
		return nil, false
	}
	if id, ok := at.Elt.(*ast.Ident); !ok || (id.Name != "byte" && id.Name != "uint8") {
		return nil, false
	}
	var out []byte
	for _, e := range cl.Elts {
		bl, ok := e.(*ast.BasicLit)
		if !ok || bl.Kind != token.INT {
			return nil, false
		}
		v, err := strconv.ParseUint(bl.Value, 0, 8)
		if err != nil {
			return nil, false
		}
		out = append(out, byte(v))
	}
	return out, len(out) > 0
}

func intLiterals(cl *ast.CompositeLit) string {
	var out []string
	for _, e := range cl.Elts {
		bl, ok := e.(*ast.BasicLit)
		if !ok || bl.Kind != token.INT {
			return ""
		}
		out = append(out, bl.Value)
	}
	return strings.Join(out, ".")
}

// facts reads one file's anchors into p.
func (p *pkgFacts) facts(rel string, src []byte) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("%s does not parse: %w", rel, err)
	}
	line := func(n token.Pos) int { return fset.PositionFor(n, false).Line }
	text := func(s string, at token.Pos) {
		for _, a := range specAnchors(s) {
			p.add("spec", a, rel, line(at))
		}
		for _, a := range oidAnchors(s) {
			p.add("oid", a, rel, line(at))
		}
	}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			text(c.Text, c.Pos())
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.FuncDecl:
			low := strings.ToLower(strings.ReplaceAll(x.Name.Name, "_", ""))
			for _, a := range algorithms {
				if a.re.MatchString(low) {
					p.add("algorithm", a.name, rel, line(x.Pos()))
				}
			}
			if a, ok := apiAnchor(fset, x); ok {
				p.add("api", a, rel, line(x.Pos()))
			}
		case *ast.BasicLit:
			switch x.Kind {
			case token.STRING:
				if s, err := strconv.Unquote(x.Value); err == nil {
					text(s, x.Pos())
					if o, ok := derOID([]byte(s)); ok && s[0] == 0x2a {
						p.add("oid", o, rel, line(x.Pos()))
					}
				}
			case token.INT:
				if v, err := strconv.ParseUint(x.Value, 0, 64); err == nil && isMagic(v) {
					p.add("magic", fmt.Sprintf("%#x", v), rel, line(x.Pos()))
				}
			}
		case *ast.CompositeLit:
			if b, ok := byteLiteral(x); ok {
				if o, ok := derOID(b); ok {
					p.add("oid", o, rel, line(x.Pos()))
				}
			}
			if t, ok := x.Type.(*ast.SelectorExpr); ok && t.Sel.Name == "ObjectIdentifier" {
				if o := intLiterals(x); o != "" {
					p.add("oid", o, rel, line(x.Pos()))
				}
			}
		}
		return true
	})
	for _, r := range NumRuns(Lex(src), 16) {
		if !informative(r.Vals, 6) {
			continue
		}
		h := fnv.New64a()
		for _, v := range r.Vals {
			h.Write([]byte(v + ","))
		}
		p.add("table", fmt.Sprintf("%d numbers #%08x", len(r.Vals), uint32(h.Sum64())), rel, r.Lines[0])
	}
	return nil
}

// extractFacts groups the non-test files of one repository by directory. A file
// that does not parse is an error, in a reference tree too.
func extractFacts(repo int, files []*fleetFile) ([]*pkgFacts, error) {
	by := map[string]*pkgFacts{}
	var out []*pkgFacts
	for _, f := range files {
		if f.test {
			continue
		}
		d := path.Dir(f.rel)
		p := by[d]
		if p == nil {
			p = &pkgFacts{repo: repo, dir: d, seen: map[Anchor]DupLocation{}}
			by[d] = p
			out = append(out, p)
		}
		if err := p.facts(f.rel, f.src); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// functionalPass groups anchors by the exact set of packages that hold them, so
// that nothing chains unrelated packages into one heap.
// It also returns the anchors too widely shared to be clustered.
func functionalPass(o FleetOptions, facts []*pkgFacts) ([]Cluster, []string, int) {
	omitted, weak := []string{}, 0
	holders := map[Anchor][]int{}
	for i, p := range facts {
		for a := range p.seen {
			holders[a] = append(holders[a], i)
		}
	}
	groups := map[string][]Anchor{}
	sets := map[string][]int{}
	for a, hs := range holders {
		repos := map[int]bool{}
		ours, shadow := 0, false
		for _, h := range hs {
			r := facts[h].repo
			repos[r] = true
			if o.Repos[r].Shadow {
				shadow = true
			} else {
				ours++
			}
		}
		if len(repos) < 2 || ours == 0 {
			continue
		}
		if ours > o.MaxSpread || len(hs) > 2*o.MaxSpread {
			omitted = append(omitted, fmt.Sprintf("%s %s (%d packages)", a.Kind, a.Value, len(hs)))
			continue
		}
		sort.Ints(hs)
		key := fmt.Sprint(hs)
		groups[key] = append(groups[key], a)
		sets[key] = hs
		if a.Kind == "api" && shadow {
			sets[key+"shadow"] = hs // marks that this set exports what a reference tree exports
		}
	}
	out := []Cluster{}
	for key, as := range groups {
		hs := sets[key]
		sort.Slice(as, func(i, j int) bool {
			if as[i].Kind != as[j].Kind {
				return as[i].Kind < as[j].Kind
			}
			return as[i].Value < as[j].Value
		})
		c := Cluster{}
		for _, h := range hs {
			p := facts[h]
			m := Member{Repo: o.Repos[p.repo].Name, Package: p.dir}
			seen := map[DupLocation]bool{}
			for _, a := range as {
				l := p.seen[a]
				l.Repo = m.Repo
				if !seen[l] {
					seen[l] = true
					m.Evidence = append(m.Evidence, l)
				}
			}
			sort.Slice(m.Evidence, func(i, j int) bool { return lessLoc(m.Evidence[i], m.Evidence[j]) })
			c.Members = append(c.Members, m)
		}
		sort.Slice(c.Members, func(i, j int) bool {
			if c.Members[i].Repo != c.Members[j].Repo {
				return c.Members[i].Repo < c.Members[j].Repo
			}
			return c.Members[i].Package < c.Members[j].Package
		})
		strongest := 0.0
		for _, a := range as {
			if a.Kind == "api" && sets[key+"shadow"] != nil {
				a.Kind = "shadow"
			}
			c.Anchors = append(c.Anchors, a)
			c.Score += anchorWeight[a.Kind]
			strongest = max(strongest, anchorWeight[a.Kind])
		}
		c.Score /= float64(len(hs) - 1)
		// Wide sharing lowers the rank, but never hides strong evidence
		// (an identifier, a magic number, a table, an API).
		if c.Score >= o.MinScore || strongest >= 3*o.MinScore {
			out = append(out, c)
		} else {
			weak++
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return fmt.Sprint(out[i].Members, out[i].Anchors) < fmt.Sprint(out[j].Members, out[j].Anchors)
	})
	sort.Strings(omitted)
	return out, omitted, weak
}
