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
}

func (f Finding) String() string {
	if f.Line == 0 {
		return fmt.Sprintf("%s: [%s] %s", f.File, f.Rule, f.Msg)
	}
	return fmt.Sprintf("%s:%d: [%s] %s", f.File, f.Line, f.Rule, f.Msg)
}

var (
	// budgetName is a type that bounds work: Limits, Budget, and the spellings
	// the fleet uses for them (DefaultLimits is a function, not a type).
	budgetName = regexp.MustCompile(`(Limits|Budget|limits|budget)$`)
	// chargeName is the method that spends a budget.
	chargeName = regexp.MustCompile(`^(?i:charge|spend|consume|reserve)$`)
	// ctorName is a constructor of a budget-like value.
	ctorName = regexp.MustCompile(`^[nN]ew\w*(Budget|Limits|budget|limits)$`)
	// threadKey is a struct field that carries ONE counter through many calls:
	// a literal that sets one is passing the budget in, not making a fresh one.
	threadKey = regexp.MustCompile(`^(?i:work|budget|used|spent|meter|counter|remaining|left|charge)\w*$`)
	limitsKey = regexp.MustCompile(`(?i)limits$`)
	// boundWords is what a refusal test names: the bound, or the attack.
	boundWords = regexp.MustCompile(`(?i)(limit|budget|max[A-Z_]?\w*|bomb|amplif|exceed|bound|work|blowup|too (large|many|big))`)
	waiver     = "budgetgate:ok"
)

// pkgInfo is one directory's non-test and test files.
type pkgInfo struct {
	fset  *token.FileSet
	files []*ast.File
	tests []*ast.File
	names map[*ast.File]string
	// budgets: type name -> true when it also has a charge-like method.
	budgets map[string]bool
	funcs   map[string]int // FuncDecl name -> count, to refuse an ambiguous name
}

// Options selects the rules.
type Options struct {
	Rules map[string]bool
}

// AllRules is the default selection.
func AllRules() map[string]bool {
	return map[string]bool{RulePerItem: true, RuleNoAmplTest: true, RuleChargeAfter: true}
}

func loadDir(dir string) (*pkgInfo, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	p := &pkgInfo{fset: token.NewFileSet(), names: map[*ast.File]string{},
		budgets: map[string]bool{}, funcs: map[string]int{}}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") {
			continue
		}
		f, err := parser.ParseFile(p.fset, filepath.Join(dir, n), nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, n), err)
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
				p.funcs[fnKey(d)]++
			}
		}
	}
	for _, f := range p.files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && chargeName.MatchString(fd.Name.Name) {
				if r := recvName(fd); r != "" {
					p.budgets[r] = true
				}
			}
		}
	}
	return p, nil
}

// fnKey tells a method from a function of the same name: `Eval(x)` and
// `t.Eval(x)` are different callees, and only the first is a plain call.
func fnKey(fd *ast.FuncDecl) string {
	if fd.Recv != nil {
		return "m:" + fd.Name.Name
	}
	return "f:" + fd.Name.Name
}

// recvName is the receiver's type; fd is a method, so the list holds one field.
func recvName(fd *ast.FuncDecl) string {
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
}

// callSite is one call, with whether it sits in a loop or a callback.
type callSite struct {
	callee string
	pos    token.Pos
	repeat bool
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
	return out, nil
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
func repeats(stack []ast.Node) (string, bool) {
	for i := len(stack) - 1; i > 0; i-- {
		switch n := stack[i-1].(type) {
		case *ast.ForStmt:
			if stack[i] == ast.Node(n.Body) {
				return "inside a loop", true
			}
		case *ast.RangeStmt:
			if stack[i] == ast.Node(n.Body) {
				return "inside a range loop", true
			}
		case *ast.FuncLit:
			if i-2 >= 0 {
				if call, ok := stack[i-2].(*ast.CallExpr); ok && call.Fun == ast.Expr(n) {
					if i-3 >= 0 {
						switch stack[i-3].(type) {
						case *ast.GoStmt, *ast.DeferStmt:
							return "", false
						}
					}
					continue // run at once: transparent
				}
			}
			if i-2 >= 0 && entryClosure(stack[i-2], n) {
				return "", false
			}
			return "inside a closure", true
		case *ast.FuncDecl:
			return "", false
		}
	}
	return "", false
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

// entries are callees that take a function to run ONCE per request, command or
// test: a budget made there is one per untrusted document, which is the rule.
var entries = map[string]bool{"HandleFunc": true, "Handle": true, "Run": true, "Do": true, "Go": true,
	"AfterFunc": true, "Cleanup": true, "NotifyContext": true, "Once": true, "Fuzz": true}

// entryClosure: a function literal that is a struct field's value (RunE:,
// Handler:) or an argument of an entry callee is a handler, not a callback.
func entryClosure(parent ast.Node, lit *ast.FuncLit) bool {
	switch p := parent.(type) {
	case *ast.KeyValueExpr:
		return p.Value == ast.Expr(lit)
	case *ast.AssignStmt: // c.RunE = func(...): stored in a field, an entry
		for _, l := range p.Lhs {
			if _, ok := l.(*ast.SelectorExpr); ok {
				return true
			}
		}
	case *ast.CallExpr:
		switch f := p.Fun.(type) {
		case *ast.Ident:
			return entries[f.Name]
		case *ast.SelectorExpr:
			return entries[f.Sel.Name]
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
				why, rep := repeats(stack)
				switch n := n.(type) {
				case *ast.CallExpr:
					name := ""
					switch fun := n.Fun.(type) {
					case *ast.Ident:
						name = "f:" + fun.Name
					case *ast.SelectorExpr:
						name = "m:" + fun.Sel.Name
					}
					if name != "" {
						fn.calls = append(fn.calls, callSite{name, n.Pos(), rep})
					}
					if id, ok := n.Fun.(*ast.Ident); ok {
						switch {
						case id.Name == "new" && len(n.Args) == 1:
							if tn, c, ok := p.isBudgetType(n.Args[0]); ok {
								fn.sites = append(fn.sites, site{n.Pos(), "new(" + tn + ")", c, why})
							}
						default:
							if counter, ok := p.ctorOf(id.Name); ok {
								fn.sites = append(fn.sites, site{n.Pos(), id.Name + "(...)", counter, why})
							}
						}
					}
				case *ast.CompositeLit:
					if n.Type != nil {
						if tn, c, ok := p.isBudgetType(n.Type); ok {
							fn.sites = append(fn.sites, site{n.Pos(), tn + "{...}", c, why})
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
							if limitsKey.MatchString(k.Name) {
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
						fn.sites = append(fn.sites, site{n.Pos(), name + "{" + lim + ": ...} with no shared counter", false, why})
					}
				case *ast.ValueSpec:
					if n.Type != nil && len(n.Values) == 0 {
						if tn, c, ok := p.isBudgetType(n.Type); ok {
							fn.sites = append(fn.sites, site{n.Pos(), "var " + tn, c, why})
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
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			caller := fnKey(fn.decl)
			for _, c := range fn.calls {
				if p.funcs[c.callee] != 1 {
					continue
				}
				if _, done := reached[c.callee]; done {
					continue
				}
				_, callerReached := reached[caller]
				if c.repeat || (callerReached && p.funcs[caller] == 1) {
					reached[c.callee] = via{c.pos, caller}
					changed = true
				}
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
				out = append(out, Finding{RulePerItem, pos.Filename, pos.Line,
					s.what + " is made " + s.lexical + ": one budget per item multiplies what an attacker controls; make it once and pass it in"})
			case s.counter && !ctor:
				if v, ok := reached[name]; ok {
					vp := p.fset.Position(v.pos)
					out = append(out, Finding{RulePerItem, pos.Filename, pos.Line,
						fmt.Sprintf("%s is made in %s, which is called from a loop or callback (%s:%d, in %s): a fresh counter per call; pass one in",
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
					if chargeName.MatchString(fun.Sel.Name) && (first == 0 || c.Pos() < first) {
						first = c.Pos()
					}
				case *ast.Ident:
					if chargeName.MatchString(fun.Name) && (first == 0 || c.Pos() < first) {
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
					out = append(out, Finding{RuleChargeAfter, pos.Filename, pos.Line,
						"make sized from " + exprText(a.Args[1]) + " runs before this function's first charge (line " +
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
	if len(p.budgets) == 0 {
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
	names := make([]string, 0, len(p.budgets))
	for n := range p.budgets {
		names = append(names, n)
	}
	sort.Strings(names)
	var dir string
	for _, f := range p.files {
		dir = filepath.Dir(p.names[f])
		break
	}
	return []Finding{{RuleNoAmplTest, dir, 0, "declares " + strings.Join(names, ", ") +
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
