package ev

type Limits struct{ MaxBytes int }

type Budget struct{ left int }

func (b *Budget) Charge(n int) bool { b.left -= n; return b.left >= 0 }

func newBudget(l Limits) *Budget { return &Budget{left: l.MaxBytes} }

func (l Limits) Budget() *Budget { return &Budget{left: l.MaxBytes} }

func makeBudget(l Limits) *Budget { return &Budget{left: l.MaxBytes} }

type Node struct{ Kids []*Node }

// V1: value copy of a shared budget per item: every item starts full.
func V1(base Budget, items [][]byte) {
	for _, it := range items {
		b := base
		b.Charge(len(it))
	}
}

// V2: budget by value: each call charges its own copy.
func charge(b Budget, it []byte) { b.Charge(len(it)) }

func V2(b Budget, items [][]byte) {
	for _, it := range items {
		charge(b, it)
	}
}

// V3: a method or a non-New helper makes the budget.
func V3(l Limits, items [][]byte) {
	for _, it := range items {
		b := l.Budget()
		b.Charge(len(it))
		c := makeBudget(l)
		c.Charge(len(it))
	}
}

// V4: sub-messages of ONE document, named like documents.
func V4(l Limits, submessages [][]byte) {
	for _, m := range submessages {
		b := newBudget(l)
		b.Charge(len(m))
	}
}

// V5: a parser loop that calls AcceptToken is taken for a server accept loop.
type P struct{ toks [][]byte }

func (p *P) AcceptToken() []byte { t := p.toks[0]; p.toks = p.toks[1:]; return t }

func V5(p *P, l Limits) {
	for len(p.toks) > 0 {
		t := p.AcceptToken()
		b := newBudget(l)
		b.Charge(len(t))
	}
}

// V6: recursive descent, one budget per node.
func parse(n *Node, l Limits) {
	b := newBudget(l)
	b.Charge(1)
	for _, k := range n.Kids {
		parse(k, l)
	}
}

// V7: goto loop.
func V7(l Limits, items [][]byte) {
	i := 0
again:
	b := newBudget(l)
	b.Charge(len(items[i]))
	i++
	if i < len(items) {
		goto again
	}
}
