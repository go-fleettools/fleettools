package plan

import "example.com/expr"

type Budget struct{ used, max int64 }

func newBudget() *Budget               { return &Budget{max: 1 << 20} }
func (b *Budget) Charge(n int64) error { b.used += n; return nil }

func eval(b *Budget, s string) bool { _ = b.Charge(int64(len(s))); return true }

// C1: newBudget() inside a loop over combinations (the actions#5 shape).
func Plan(labels, combos []string) int {
	n := 0
	for _, l := range labels {
		for _, c := range combos {
			b := newBudget()
			if eval(b, l+c) {
				n++
			}
		}
	}
	return n
}

// C2: same, with the evaluator package's exported constructor.
func Plan2(combos []string) {
	for _, c := range combos {
		b := expr.NewBudget(expr.DefaultLimits)
		_ = b.Eval(c)
	}
}

// C3: same, constructor named differently in the evaluator package.
func Plan3(combos []string) {
	for _, c := range combos {
		ev := expr.NewEvaluator(expr.DefaultLimits)
		_ = ev.Eval(c)
	}
}
