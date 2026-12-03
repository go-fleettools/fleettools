package walk

import "golang.org/x/sync/errgroup"

type Limits struct{ MaxBytes int64 }

type budget struct{ used, max int64 }

func newBudget(l Limits) *budget { return &budget{max: l.MaxBytes} }

// chargeBytes: the real gitproto name shape (chargeLive / chargeInflated).
func (b *budget) chargeBytes(n int64) error { b.used += n; return nil }

type Node struct{ Kids []*Node }

// A1: the real objects.go:26 shape -- Walk makes its own budget per call.
func Walk(root *Node, l Limits) error {
	b := newBudget(l)
	return b.chargeBytes(1)
}

// A2: Walk called per object from a loop; charge method named chargeBytes.
func WalkAll(roots []*Node, l Limits) {
	for _, r := range roots {
		_ = Walk(r, l)
	}
}

// A3: a fresh Limits{} inside a visitor stored in a struct field.
type Visitor struct{ Fn func(*Node) error }

func Visit(n *Node, v Visitor) {
	for _, k := range n.Kids {
		_ = v.Fn(k)
	}
}

func Use(root *Node) {
	Visit(root, Visitor{Fn: func(n *Node) error {
		lim := Limits{MaxBytes: 1 << 20}
		return newBudget(lim).chargeBytes(1)
	}})
}

// A4: per item, through errgroup.Go inside a loop.
func Parallel(items []*Node, l Limits) error {
	var g errgroup.Group
	for _, it := range items {
		_ = it
		g.Go(func() error { return newBudget(l).chargeBytes(1) })
	}
	return g.Wait()
}

// A5: per item, through a goroutine inside a loop.
func Spawn(items []*Node, l Limits) {
	for range items {
		go func() { _ = newBudget(l).chargeBytes(1) }()
	}
}
