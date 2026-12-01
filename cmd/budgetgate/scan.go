package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Rule names, as printed and as accepted by --rules.
const (
	RulePerItem     = "per-item"     // a budget made inside a loop, a callback, or a function a loop calls
	RuleNoAmplTest  = "no-ampl-test" // a package declares a budget and no small-input refusal test holds it
	RuleChargeAfter = "charge-after" // an allocation sized from a variable, before the function's first charge
)

// Finding is one thing the gate refuses.
type Finding struct {
	Rule string
	File string
	Line int
	Msg  string
	// Func is the enclosing function (fnKey), "" for a package-level finding. With
	// File and Rule it is the identity of a finding: no line or column, so a
	// finding that only moved is the same finding.
	Func string
	// Warn marks a finding that rests on a name or a guess (a call followed by
	// name, a loop named like a collection of documents, a literal that may be a
	// counter holder): it is reported, never refused.
	Warn bool
}

func (f Finding) String() string {
	rule := f.Rule
	if f.Warn {
		rule += " warning"
	}
	if f.Line == 0 {
		return fmt.Sprintf("%s: [%s] %s", f.File, rule, f.Msg)
	}
	return fmt.Sprintf("%s:%d: [%s] %s", f.File, f.Line, rule, f.Msg)
}

var (
	// budgetName is a type that bounds work: Limits, Budget, and the spellings
	// the fleet uses for them (DefaultLimits is a function, not a type).
	budgetName = regexp.MustCompile(`(Limits|Budget|limits|budget)$`)
	// chargeName is the method that spends a budget.
	// A PREFIX: chargeLive, chargeInflated, spendBytes are charges too.
	chargeName = regexp.MustCompile(`^(?i:charge|spend|consume|reserve)`)
	// docLoop names a collection of independent untrusted documents (pushes,
	// requests, connections...). A budget per element of one is the rule
	// followed, but a name is only a hint, so it is reported as a warning.
	docLoop = regexp.MustCompile(`(?i)(push|request|conn|document|message|upload|packfile|session|client|repo|job)(e?s)?$|^(docs?|reqs?|msgs?)$`)
	// handlerKey is a struct field (or a selector assigned to) that stores a
	// handler: it runs once per command, request or event, not per call.
	handlerKey = regexp.MustCompile(`(?i)^((pre|post)?(persistent)?run\w*|handler?|handle\w*|action|main|serve\w*)$`)
	// limitMention: an argument that passes a limit or a budget to a constructor.
	limitMention = regexp.MustCompile(`(?i)(limit|budget)`)
	// configLimits is a type that only carries numbers: a literal of it is
	// configuration, not a budget being made.
	configLimits = regexp.MustCompile(`(?i)limits$`)
	// ctorName is a constructor of a budget-like value.
	ctorName = regexp.MustCompile(`^[nN]ew\w*(Budget|Limits|budget|limits)$`)
	// threadKey is a struct field that carries ONE counter through many calls:
	// a literal that sets one is passing the budget in, not making a fresh one.
	threadKey = regexp.MustCompile(`^(?i:work|budget|used|spent|meter|counter|remaining|left|charge)\w*$`)
	limitsKey = regexp.MustCompile(`(?i)limits$`)
	// boundWords is what a refusal test names: the bound, or the attack.
	boundWords = regexp.MustCompile(`(?i)(limit|budget|max[A-Z_]?\w*|bomb|amplif|exceed|bound|work|blowup|too (large|many|big))`)
	// budgetTypeName: a type whose name says it bounds work.
	// acceptCall takes the next connection: Accept, AcceptTCP... not AcceptToken,
	// which a parser loop calls.
	acceptCall     = regexp.MustCompile(`^Accept(TCP|UDP|Unix|TLS|Conn|Stream|UniStream)?$`)
	budgetTypeName = regexp.MustCompile(`(?i)(budget|limit|meter|quota|allowance|fuel)`)
	waiver         = "budgetgate:ok"
)

// pkgInfo is one directory's non-test and test files.
type pkgInfo struct {
	fset  *token.FileSet
	files []*ast.File
	tests []*ast.File
	names map[*ast.File]string
	// budgets: type name -> true when it also has a charge-like method.
	budgets map[string]bool
	funcs   map[string]int      // FuncDecl key (f:Name, m:Type.Name) -> count, to refuse an ambiguous name
	byName  map[string][]string // method name -> the keys of the methods so named
}

// Options selects the rules.
type Options struct {
	Rules map[string]bool
}

// AllRules is the default selection.
func AllRules() map[string]bool {
	return map[string]bool{RulePerItem: true, RuleNoAmplTest: true, RuleChargeAfter: true}
}

// source is where a package's files come from: a directory on disk, or a
// directory of a commit (what a push sends, not what the working tree holds).
type source interface {
	goFiles() ([]string, error)
	read(name string) ([]byte, error)
}

type diskSource string

func (d diskSource) goFiles() ([]string, error) {
	ents, err := os.ReadDir(string(d))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func (d diskSource) read(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), name))
}

func loadDir(dir string) (*pkgInfo, error) { return loadFrom(dir, diskSource(dir)) }

// budgetEvidence: a method named like a charge is a budget's only when the type
// is named like one, or the method takes a count and compares it: consumeRune()
// of a lexer takes nothing and counts nothing.
func budgetEvidence(fd *ast.FuncDecl) bool {
	if budgetTypeName.MatchString(recvName(fd)) {
		return true
	}
	counts := false
	for _, f := range fd.Type.Params.List {
		if id, ok := f.Type.(*ast.Ident); ok && intTypes[id.Name] {
			counts = true
		}
	}
	if !counts || fd.Body == nil {
		return false
	}
	// It compares a count against something, or adds to a field named like a
	// counter (work, used, spent...).
	compares := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if (n.Op == token.LSS || n.Op == token.GTR || n.Op == token.LEQ || n.Op == token.GEQ) &&
				(namesBound(n.X) || namesBound(n.Y)) {
				compares = true
			}
		case *ast.AssignStmt:
			if n.Tok == token.ADD_ASSIGN || n.Tok == token.SUB_ASSIGN {
				for _, l := range n.Lhs {
					if s, ok := l.(*ast.SelectorExpr); ok && threadKey.MatchString(s.Sel.Name) {
						compares = true
					}
				}
			}
		}
		return !compares
	})
	return compares
}

// boundName: what a budget's bound or remainder is called.
// A name is a bound when one of its identifier WORDS (camelCase and snake_case
// split) is a bound word: bufCap, capacity-of-a-reader and the substrings in
// "decap" or "leftover" are not.
var boundWordSet = map[string]bool{"max": true, "limit": true, "limits": true, "budget": true,
	"remain": true, "remaining": true, "remains": true, "left": true, "quota": true, "allow": true,
	"allowed": true, "allowance": true, "fuel": true}

type boundMatcher struct{}

// MatchString reports whether a word of the identifier is a bound word.
func (boundMatcher) MatchString(name string) bool {
	if name == "cap" { // alone it is the builtin; inside bufCap or capacity it is a buffer
		return true
	}
	for _, w := range identWords(name) {
		if boundWordSet[w] {
			return true
		}
	}
	return false
}

var boundName boundMatcher

// identWords splits an identifier at underscores and at lower-to-upper and
// letter-digit changes (an ALLCAPS run ends before a capital that starts a
// lower-case word: HTTPLimit is http, limit); the words are lower-cased.
func identWords(name string) []string {
	rs := []rune(name)
	var out []string
	start := 0
	flush := func(end int) {
		if end > start {
			out = append(out, strings.ToLower(string(rs[start:end])))
		}
	}
	for i, r := range rs {
		if r == '_' {
			flush(i)
			start = i + 1
			continue
		}
		if i == 0 || i == start {
			continue
		}
		prev := rs[i-1]
		upper := func(c rune) bool { return c >= 'A' && c <= 'Z' }
		lower := func(c rune) bool { return c >= 'a' && c <= 'z' }
		digit := func(c rune) bool { return c >= '0' && c <= '9' }
		switch {
		case upper(r) && (lower(prev) || digit(prev)):
			flush(i)
			start = i
		case upper(r) && upper(prev) && i+1 < len(rs) && lower(rs[i+1]):
			flush(i)
			start = i
		case digit(r) != digit(prev) && (digit(r) || digit(prev)):
			flush(i)
			start = i
		}
	}
	flush(len(rs))
	return out
}

// namesBound: the operand is an identifier or a field named like a bound
// (b.left, max, limit): a bounds check of a cursor against len(src) is not one.
func namesBound(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		return boundName.MatchString(t.Name)
	case *ast.SelectorExpr:
		return boundName.MatchString(t.Sel.Name)
	case *ast.ParenExpr:
		return namesBound(t.X)
	case *ast.BinaryExpr:
		return namesBound(t.X) || namesBound(t.Y)
	}
	return false
}

var intTypes = map[string]bool{"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "uintptr": true}

// parseError: a file the go tool may build does not parse.
type parseError struct{ error }

func (e *parseError) Unwrap() error { return e.error }

func loadFrom(dir string, src source) (*pkgInfo, error) {
	names, err := src.goFiles()
	if err != nil {
		return nil, err
	}
	p := &pkgInfo{fset: token.NewFileSet(), names: map[*ast.File]string{},
		budgets: map[string]bool{}, funcs: map[string]int{}, byName: map[string][]string{}}
	for _, n := range names {
		b, err := src.read(n)
		if err != nil {
			return nil, err
		}
		if neverBuilt(b) {
			continue // the go tool builds it under no tag set: not part of the package
		}
		f, err := parser.ParseFile(p.fset, filepath.Join(dir, n), b, parser.ParseComments)
		if err != nil {
			return nil, &parseError{fmt.Errorf("%s: %w", filepath.Join(dir, n), err)}
		}
		p.names[f] = filepath.Join(dir, n)
		if strings.HasSuffix(n, "_test.go") {
			p.tests = append(p.tests, f)
		} else {
			p.files = append(p.files, f)
		}
	}
	for _, f := range p.files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok {
						if _, isStruct := ts.Type.(*ast.StructType); isStruct && budgetName.MatchString(ts.Name.Name) {
							p.budgets[ts.Name.Name] = p.budgets[ts.Name.Name]
						}
					}
				}
			case *ast.FuncDecl:
				k := fnKey(d)
				if p.funcs[k]++; d.Recv != nil && p.funcs[k] == 1 {
					p.byName[d.Name.Name] = append(p.byName[d.Name.Name], k)
				}
			}
		}
	}
	for _, f := range p.files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && chargeName.MatchString(fd.Name.Name) && budgetEvidence(fd) {
				if r := recvName(fd); r != "" {
					p.budgets[r] = true
				}
			}
		}
	}
	return p, nil
}

// perBodyLimiter: the standard wrappers that cap ONE body.
var perBodyLimiter = map[string]bool{"LimitReader": true, "LimitedReader": true, "MaxBytesReader": true}

// newLike: a constructor by its name, New... or new...
func newLike(name string) bool {
	return strings.HasPrefix(name, "New") || strings.HasPrefix(name, "new")
}

// mentionsLimit: some argument names a limit or a budget (DefaultLimits, l.Limits, budget).
func mentionsLimit(args []ast.Expr) bool {
	found := false
	for _, a := range args {
		ast.Inspect(a, func(n ast.Node) bool {
			// io.LimitReader / http.MaxBytesReader over a body is one budget per
			// document, made where the document arrives: the right pattern, not a
			// limit handed to a constructor. Its whole call is skipped.
			if c, ok := n.(*ast.CallExpr); ok && perBodyLimiter[calleeName(c)] {
				return false
			}
			if id, ok := n.(*ast.Ident); ok && !perBodyLimiter[id.Name] && limitMention.MatchString(id.Name) {
				found = true
			}
			return !found
		})
	}
	return found
}

// isConfig: a type declared here, named ...Limits, with no charge method:
// numbers and nothing that counts.
func (p *pkgInfo) isConfig(e ast.Expr) bool {
	if _, imported := e.(*ast.SelectorExpr); imported {
		return false
	}
	n := typeIdent(e)
	counter, here := p.budgets[n]
	return here && !counter && configLimits.MatchString(n)
}

// configLiteral: a composite literal of a config type, as the value of a field.
func (p *pkgInfo) configLiteral(e ast.Expr) bool {
	cl, ok := e.(*ast.CompositeLit)
	return ok && cl.Type != nil && p.isConfig(cl.Type)
}

// fnKey tells a method from a function of the same name: `Eval(x)` and
// `t.Eval(x)` are different callees, and only the first is a plain call; a
// method is keyed by its receiver type, so two types' Decode are two functions.
func fnKey(fd *ast.FuncDecl) string {
	if fd.Recv != nil {
		return "m:" + recvName(fd) + "." + fd.Name.Name
	}
	return "f:" + fd.Name.Name
}

// recvName is the receiver's type; fd is a method, so the list holds one field.
func recvName(fd *ast.FuncDecl) string {
	// `func () f() {}` parses: only the type checker refuses it.
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	return typeIdent(fd.Recv.List[0].Type)
}

// typeIdent names the type an expression denotes: T, *T, pkg.T, or "".
func typeIdent(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return typeIdent(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.IndexExpr:
		return typeIdent(t.X)
	}
	return ""
}

// isBudgetType: declared here, or named like one (an imported expr.Limits).
func (p *pkgInfo) isBudgetType(e ast.Expr) (name string, counter, ok bool) {
	n := typeIdent(e) // "" for an unnamed type, which no map holds
	if c, here := p.budgets[n]; here {
		return n, c, true
	}
	if _, sel := e.(*ast.SelectorExpr); sel && budgetName.MatchString(n) {
		return n, false, true
	}
	return "", false, false
}

// site is one place a budget is made.
type site struct {
	pos     token.Pos
	what    string
	counter bool // the type holds a counter: reaching it from a loop is also refused
	lexical string
	soft    bool // the loop ranges over something named like a collection of documents
	carrier bool // a literal that sets a Limits field: a guess that it starts a count
}

// callSite is one call, with whether it sits in a loop or a callback.
type callSite struct {
	callee string // f:Name, or m:Name for a method call on a value of unknown type
	pos    token.Pos
	repeat bool
	exact  string // m:Type.Name when the receiver is the enclosing method's own receiver
}

type fnInfo struct {
	decl  *ast.FuncDecl
	file  *ast.File
	sites []site
	calls []callSite
}

// Scan reads one directory and returns what it refuses, sorted.
func Scan(dir string, o Options) ([]Finding, error) {
	p, err := loadDir(dir)
	if err != nil {
		return nil, err
	}
	return p.run(o), nil
}

// gitSource reads the package at rel of the commit rev in the repository top.
type gitSource struct{ top, rev, rel string }

func (g gitSource) path(name string) string {
	return filepath.ToSlash(filepath.Join(g.rel, name))
}

func (g gitSource) goFiles() ([]string, error) {
	// -z: names come unquoted and NUL-separated (a non-ASCII name is not escaped).
	args := []string{"ls-tree", "-z", "--name-only", g.rev}
	if g.rel != "." {
		args = append(args, g.rel+"/")
	}
	list, err := gitIn(g.top, args...)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(list, "\x00") {
		if base := filepath.Base(l); strings.HasSuffix(base, ".go") {
			out = append(out, base)
		}
	}
	return out, nil
}

func (g gitSource) read(name string) ([]byte, error) {
	s, err := gitIn(g.top, "show", g.rev+":"+g.path(name))
	return []byte(s), err
}

// ScanRev reads the package rel of the commit rev: what a push sends.
func ScanRev(top, rev, rel string, o Options) ([]Finding, error) {
	p, err := loadFrom(filepath.Join(top, rel), gitSource{top, rev, rel})
	if err != nil {
		return nil, err
	}
	return p.run(o), nil
}

func (p *pkgInfo) run(o Options) []Finding {
	var out []Finding
	if o.Rules[RulePerItem] {
		out = append(out, p.perItem()...)
	}
	if o.Rules[RuleChargeAfter] {
		out = append(out, p.chargeAfter()...)
	}
	if o.Rules[RuleNoAmplTest] {
		out = append(out, p.noAmplTest()...)
	}
	sortFindings(out)
	return out
}

func sortFindings(out []Finding) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Rule < out[j].Rule
	})
}

func (p *pkgInfo) waived(f *ast.File, pos token.Pos) bool {
	line := p.fset.Position(pos).Line
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, waiver) {
				l := p.fset.Position(c.Pos()).Line
				if l == line || l == line-1 {
					return true
				}
			}
		}
	}
	return false
}

// repeats says whether the node on top of the stack runs more than once per
// call of its function: inside a loop body, or inside a function literal that
// is stored or passed (not one that is run at once, deferred or started).
//
// A literal that is run at once, deferred, started with go, or handed to
// Go/Do/Run runs where it is written: it is transparent, so a loop around it
// still counts. A literal that is only REGISTERED (HandleFunc, a RunE field)
// runs once per command or request: it ends the walk.
func repeats(stack []ast.Node) (why string, rep, soft bool) {
	for i := len(stack) - 1; i > 0; i-- {
		switch n := stack[i-1].(type) {
		case *ast.ForStmt:
			if stack[i] == ast.Node(n.Body) && !acceptLoop(n.Body) {
				return "inside a loop", true, false
			}
		case *ast.RangeStmt:
			if stack[i] == ast.Node(n.Body) {
				return "inside a range loop", true, docLoop.MatchString(rangeName(n.X))
			}
		case *ast.FuncLit:
			if i >= 2 {
				if call, ok := stack[i-2].(*ast.CallExpr); ok {
					if call.Fun == ast.Expr(n) || runsHere[calleeName(call)] {
						continue
					}
					if registers[calleeName(call)] {
						return "", false, false
					}
				}
				if handlerClosure(stack[i-2], n) {
					return "", false, false
				}
			}
			return "inside a closure", true, false
		case *ast.FuncDecl:
			return "", false, false
		}
	}
	return "", false, false
}

// acceptLoop: a loop whose body takes the next connection is the server's
// entry: what it starts per connection is one budget per untrusted document.
func acceptLoop(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if c, ok := n.(*ast.CallExpr); ok && acceptCall.MatchString(calleeName(c)) {
			found = true
		}
		return !found
	})
	return found
}

// calleeName: the identifier or selector a call goes to, or "".
func calleeName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// rangeName: the name a ranged-over expression ends in, or "".
func rangeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.CallExpr:
		return calleeName(t)
	}
	return ""
}

// ctorOf: newBudget(...), NewEvaluator(...), newLimits(...) -- a call to the
// constructor of a budget-like type declared here, or named like one.
func (p *pkgInfo) ctorOf(name string) (counter, ok bool) {
	rest := strings.TrimPrefix(strings.TrimPrefix(name, "new"), "New")
	if rest == "" {
		return false, false
	}
	up, low := strings.ToUpper(rest[:1])+rest[1:], strings.ToLower(rest[:1])+rest[1:]
	for _, t := range []string{rest, up, low} {
		if c, here := p.budgets[t]; here {
			return c, true
		}
	}
	return false, ctorName.MatchString(name)
}

// runsHere are callees that run their function argument now, once per call:
// the budget made there is made as often as the code around it runs.
var runsHere = map[string]bool{"Go": true, "Do": true, "Run": true}

// registers are callees that store their function argument to run once per
// request, command or event: a budget made there is one per untrusted
// document, which is the rule.
var registers = map[string]bool{"HandleFunc": true, "Handle": true, "HandlerFunc": true,
	"AfterFunc": true, "Cleanup": true, "Once": true, "Fuzz": true}

// handlerClosure: a function literal stored in a handler-named struct field
// (RunE:, Handler:, c.RunE = ...) is a handler. Any other field (Fn:, Visit:)
// holds a callback, which runs as often as its caller calls it.
func handlerClosure(parent ast.Node, lit *ast.FuncLit) bool {
	switch p := parent.(type) {
	case *ast.KeyValueExpr:
		k, ok := p.Key.(*ast.Ident)
		return ok && p.Value == ast.Expr(lit) && handlerKey.MatchString(k.Name)
	case *ast.AssignStmt:
		for _, l := range p.Lhs {
			if s, ok := l.(*ast.SelectorExpr); ok && handlerKey.MatchString(s.Sel.Name) {
				return true
			}
		}
	}
	return false
}

func (p *pkgInfo) collect() []*fnInfo {
	var fns []*fnInfo
	for _, f := range p.files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn := &fnInfo{decl: fd, file: f}
			var stack []ast.Node
			ast.Inspect(fd, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				why, rep, soft := repeats(stack)
				switch n := n.(type) {
				case *ast.CallExpr:
					// expr.NewBudget(...), expr.NewEvaluator(expr.DefaultLimits): a
					// constructor in another package. Its type is not read, so it
					// never counts as holding a counter.
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
						if _, qual := sel.X.(*ast.Ident); qual && newLike(sel.Sel.Name) &&
							(ctorName.MatchString(sel.Sel.Name) || mentionsLimit(n.Args)) {
							fn.sites = append(fn.sites, site{pos: n.Pos(), what: exprText(sel) + "(...)", lexical: why, soft: soft})
						}
					}
					name, exact := "", ""
					switch fun := n.Fun.(type) {
					case *ast.Ident:
						name = "f:" + fun.Name
					case *ast.SelectorExpr:
						name = "m:" + fun.Sel.Name
						if id, ok := fun.X.(*ast.Ident); ok && fd.Recv != nil && len(fd.Recv.List) > 0 &&
							len(fd.Recv.List[0].Names) > 0 && fd.Recv.List[0].Names[0].Name == id.Name && recvName(fd) != "" {
							exact = "m:" + recvName(fd) + "." + fun.Sel.Name
						}
					}
					if name != "" {
						fn.calls = append(fn.calls, callSite{name, n.Pos(), rep, exact})
					}
					if id, ok := n.Fun.(*ast.Ident); ok {
						switch {
						case id.Name == "new" && len(n.Args) == 1:
							if tn, c, ok := p.isBudgetType(n.Args[0]); ok && !p.isConfig(n.Args[0]) {
								fn.sites = append(fn.sites, site{pos: n.Pos(), what: "new(" + tn + ")", counter: c, lexical: why, soft: soft})
							}
						default:
							counter, ok := p.ctorOf(id.Name)
							if !ok && newLike(id.Name) && mentionsLimit(n.Args) {
								ok = true // NewEvaluator(limits): a constructor handed a limit
							}
							if ok {
								fn.sites = append(fn.sites, site{pos: n.Pos(), what: id.Name + "(...)", counter: counter, lexical: why, soft: soft})
							}
						}
					}
				case *ast.CompositeLit:
					if n.Type != nil {
						if tn, c, ok := p.isBudgetType(n.Type); ok {
							// A literal of a pure-config Limits type is configuration.
							if !p.isConfig(n.Type) {
								fn.sites = append(fn.sites, site{pos: n.Pos(), what: tn + "{...}", counter: c, lexical: why, soft: soft})
							}
							break
						}
					}
					// A literal of any type that sets a Limits field and no shared
					// counter: each one starts the count again.
					lim, thread := "", false
					for _, el := range n.Elts {
						kv, ok := el.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						if k, ok := kv.Key.(*ast.Ident); ok {
							if limitsKey.MatchString(k.Name) && !p.configLiteral(kv.Value) {
								lim = k.Name
							}
							if threadKey.MatchString(k.Name) {
								thread = true
							}
						}
					}
					if lim != "" && !thread {
						name := typeIdent(n.Type)
						if name == "" {
							name = "struct"
						}
						fn.sites = append(fn.sites, site{pos: n.Pos(), what: name + "{" + lim + ": ...} with no shared counter",
							lexical: why, soft: soft, carrier: true})
					}
				case *ast.ValueSpec:
					if n.Type != nil && len(n.Values) == 0 {
						if tn, c, ok := p.isBudgetType(n.Type); ok && !p.isConfig(n.Type) {
							fn.sites = append(fn.sites, site{pos: n.Pos(), what: "var " + tn, counter: c, lexical: why, soft: soft})
						}
					}
				}
				return true
			})
			fns = append(fns, fn)
		}
	}
	return fns
}

// resolve names the declaration a call goes to: a function by name, a method on
// the caller's own receiver by (type, name), a method on a value of unknown type
// by its name alone and only when one method here bears it. exact says the
// receiver is known. A call to an ambiguous name is not followed.
func (p *pkgInfo) resolve(c callSite) (key string, exact, ok bool) {
	switch {
	case c.exact != "":
		return c.exact, true, p.funcs[c.exact] == 1
	case strings.HasPrefix(c.callee, "f:"):
		return c.callee, true, p.funcs[c.callee] == 1
	}
	if ks := p.byName[strings.TrimPrefix(c.callee, "m:")]; len(ks) == 1 {
		return ks[0], false, p.funcs[ks[0]] == 1
	}
	return "", false, false
}

func (p *pkgInfo) perItem() []Finding {
	fns := p.collect()
	// reach: a function whose name is unique here, called from a loop or a
	// callback, or from a function that is. Names are not types: an ambiguous
	// name is not followed.
	type via struct {
		pos token.Pos
		by  string
	}
	reached := map[string]via{}
	recursive := map[string]bool{} // a function with a unique name that calls itself
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			caller := fnKey(fn.decl)
			for _, c := range fn.calls {
				callee, exact, ok := p.resolve(c)
				if !ok {
					continue
				}
				self := exact && callee == caller // only a call on the receiver itself is recursion
				if self {
					recursive[caller] = true
				}
				if _, done := reached[callee]; done {
					continue
				}
				_, callerReached := reached[caller]
				if c.repeat || self || (callerReached && p.funcs[caller] == 1) {
					reached[callee] = via{c.pos, caller}
					changed = true
				}
			}
		}
	}
	// A function that reaches itself through unique names (f -> g -> f) recurses.
	edges := map[string][]string{}
	for _, fn := range fns {
		caller := fnKey(fn.decl)
		for _, c := range fn.calls {
			// a method called on a value of unknown type is not an edge of the
			// recursion graph: it may be another type's method of that name
			if callee, exact, ok := p.resolve(c); ok && (exact || strings.HasPrefix(callee, "f:")) {
				edges[caller] = append(edges[caller], callee)
			}
		}
	}
	for name := range edges {
		if p.funcs[name] != 1 {
			continue
		}
		seen := map[string]bool{}
		todo := append([]string{}, edges[name]...)
		for len(todo) > 0 && !recursive[name] {
			n := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if n == name {
				recursive[name] = true
			} else if !seen[n] {
				seen[n] = true
				todo = append(todo, edges[n]...)
			}
		}
	}
	var out []Finding
	for _, fn := range fns {
		name := fnKey(fn.decl)
		ctor := ctorName.MatchString(fn.decl.Name.Name) || strings.HasPrefix(fn.decl.Name.Name, "new") || strings.HasPrefix(fn.decl.Name.Name, "New")
		for _, s := range fn.sites {
			if p.waived(fn.file, s.pos) {
				continue
			}
			pos := p.fset.Position(s.pos)
			switch {
			case s.lexical != "":
				msg := s.what + " is made " + s.lexical + ": one budget per item multiplies what an attacker controls; make it once and pass it in"
				if s.soft {
					msg += " (the loop ranges over something named like a collection of documents; one budget per document is the rule, so check that each element is one)"
				}
				if s.carrier {
					msg += " (a guess: the literal may only be configuration)"
				}
				out = append(out, Finding{Rule: RulePerItem, File: pos.Filename, Line: pos.Line, Msg: msg, Func: name, Warn: s.soft || s.carrier})
			case s.counter && !ctor:
				if v, ok := reached[name]; ok {
					vp := p.fset.Position(v.pos)
					out = append(out, Finding{Rule: RulePerItem, File: pos.Filename, Line: pos.Line, Func: name, Warn: !recursive[name], // through names, a warning; a function that calls itself is refused
						Msg: fmt.Sprintf("%s is made in %s, which is called from a loop or callback (%s:%d, in %s): a fresh counter per call; pass one in, unless each call is one untrusted document",
							s.what, fn.decl.Name.Name, filepath.Base(vp.Filename), vp.Line, v.by)})
				}
			}
		}
	}
	return out
}

// chargeAfter: in a function that charges a budget, an allocation sized from a
// variable that appears BEFORE the first charge has already done the work.
func (p *pkgInfo) chargeAfter() []Finding {
	var out []Finding
	for _, f := range p.files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			var first token.Pos
			var allocs []*ast.CallExpr
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch fun := c.Fun.(type) {
				case *ast.SelectorExpr:
					if chargeName.MatchString(fun.Sel.Name) && len(c.Args) > 0 && (first == 0 || c.Pos() < first) {
						first = c.Pos()
					}
				case *ast.Ident:
					if chargeName.MatchString(fun.Name) && len(c.Args) > 0 && (first == 0 || c.Pos() < first) {
						first = c.Pos()
					}
					if fun.Name == "make" && len(c.Args) >= 2 && sizedFromVariable(c.Args[1]) {
						allocs = append(allocs, c)
					}
				}
				return true
			})
			if first == 0 {
				continue
			}
			for _, a := range allocs {
				if a.Pos() < first && !p.waived(f, a.Pos()) {
					pos := p.fset.Position(a.Pos())
					out = append(out, Finding{Rule: RuleChargeAfter, File: pos.Filename, Line: pos.Line, Func: fnKey(fd), Msg: "make sized from " + exprText(a.Args[1]) + " runs before this function's first charge (line " +
						fmt.Sprint(p.fset.Position(first).Line) + "): charge the size, then allocate"})
				}
			}
		}
	}
	return out
}

// sizedFromVariable: a plain identifier or field, which an input may have set.
// len(x), constants and arithmetic over them are not: they are bounded by
// something already held.
func sizedFromVariable(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name != "_" && t.Obj != nil && t.Obj.Kind == ast.Var
	case *ast.SelectorExpr:
		return true
	case *ast.CallExpr:
		if id, ok := t.Fun.(*ast.Ident); ok && (id.Name == "int" || id.Name == "uint" || id.Name == "int64" || id.Name == "uint64") && len(t.Args) == 1 {
			return sizedFromVariable(t.Args[0])
		}
	}
	return false
}

func exprText(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return exprText(t.X) + "." + t.Sel.Name
	case *ast.CallExpr:
		return exprText(t.Fun) + "(" + exprText(t.Args[0]) + ")"
	}
	return "an expression"
}

// maxSmall is the largest generated input that still counts as "small".
const maxSmall = 1 << 20

// noAmplTest: a package that declares a budget needs one test whose input is
// small and generated, whose assertion is a refusal, and that names the bound.
func (p *pkgInfo) noAmplTest() []Finding {
	// Only a type that counts is held to the test: a Limits struct of numbers,
	// with no charge method, is configuration.
	var names []string
	for n, counts := range p.budgets {
		if counts {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	for _, f := range p.tests {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Body != nil &&
				(strings.HasPrefix(fd.Name.Name, "Test") || strings.HasPrefix(fd.Name.Name, "Fuzz")) &&
				amplificationShape(fd) {
				return nil
			}
		}
	}
	sort.Strings(names)
	var dir string
	for _, f := range p.files {
		dir = filepath.Dir(p.names[f])
		break
	}
	return []Finding{{Rule: RuleNoAmplTest, File: dir, Msg: "declares " + strings.Join(names, ", ") +
		" and no test of the amplification shape: a SMALL generated input (strings.Repeat, a loop) whose assertion is the bound's refusal"}}
}

func amplificationShape(fd *ast.FuncDecl) bool {
	gen, refuse, bound := false, false, boundWords.MatchString(fd.Name.Name)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Repeat":
					if smallRepeat(n) {
						gen = true
					}
				case "Is", "ErrorIs", "ErrorContains", "Error", "As":
					if x, ok := sel.X.(*ast.Ident); ok && (x.Name == "errors" || x.Name == "assert" || x.Name == "require" || x.Name == "t") {
						refuse = true
					}
				}
			}
		case *ast.ForStmt, *ast.RangeStmt:
			gen = true
		case *ast.BinaryExpr:
			for _, s := range []ast.Expr{n.X, n.Y} {
				if id, ok := s.(*ast.Ident); ok && strings.HasPrefix(id.Name, "err") && n.Op == token.NEQ || ok && strings.HasPrefix(id.Name, "err") && n.Op == token.EQL {
					refuse = true
				}
			}
		case *ast.Ident:
			if boundWords.MatchString(n.Name) {
				bound = true
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING && boundWords.MatchString(n.Value) {
				bound = true
			}
		}
		return true
	})
	return gen && refuse && bound
}

// smallRepeat: strings.Repeat(lit, count) with a constant product under
// maxSmall, or a count it cannot evaluate (a variable is taken as small: the
// gate refuses on what it can prove is absent, not on what it cannot read).
func smallRepeat(c *ast.CallExpr) bool {
	if len(c.Args) != 2 {
		return false
	}
	n, _ := constInt(c.Args[1]) // an unevaluable count comes back 0: small
	l := 1
	if lit, ok := c.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
		l = len(lit.Value) - 2
		if l < 1 {
			l = 1
		}
	}
	return n >= 0 && n <= maxSmall && n*l <= maxSmall
}

func constInt(e ast.Expr) (int, bool) {
	switch t := e.(type) {
	case *ast.BasicLit:
		if t.Kind != token.INT {
			return 0, false
		}
		var v int
		if _, err := fmt.Sscan(strings.ReplaceAll(t.Value, "_", ""), &v); err != nil {
			return 0, false
		}
		return v, true
	case *ast.ParenExpr:
		return constInt(t.X)
	case *ast.BinaryExpr:
		x, ok1 := constInt(t.X)
		y, ok2 := constInt(t.Y)
		if !ok1 || !ok2 {
			return 0, false
		}
		switch t.Op {
		case token.SHL:
			if y < 0 || y > 40 {
				return 0, false
			}
			return x << uint(y), true
		case token.MUL:
			return x * y, true
		case token.ADD:
			return x + y, true
		}
	}
	return 0, false
}
