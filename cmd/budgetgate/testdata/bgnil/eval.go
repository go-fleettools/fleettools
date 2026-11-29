package eval

type Limits struct{ MaxWork int64 }

var DefaultLimits = Limits{MaxWork: 1 << 20}

type Budget struct{ used, max int64 }

func NewBudget(l Limits) *Budget       { return &Budget{max: l.MaxWork} }
func (b *Budget) Charge(n int64) error { b.used += n; return nil }

// D1: nil means "make one" -- every caller that passes nil gets a fresh budget.
func Eval(expr string, b *Budget) (bool, error) {
	if b == nil {
		b = NewBudget(DefaultLimits)
	}
	return true, b.Charge(int64(len(expr)))
}

// D2: exported API, no caller in this package: the planner (another package)
// calls Eval(e, nil) once per label x combination.

// D3: an options struct whose nil Budget field means "make one".
type Options struct{ Budget *Budget }

func EvalOpts(expr string, o Options) error {
	b := o.Budget
	if b == nil {
		b = &Budget{max: DefaultLimits.MaxWork}
	}
	return b.Charge(int64(len(expr)))
}
