package ok

type Limits struct{ MaxBytes int64 }
type Budget struct{ used, max int64 }

func newBudget(l Limits) *Budget       { return &Budget{max: l.MaxBytes} }
func (b *Budget) Charge(n int64) error { b.used += n; return nil }

// G1: the rule followed: one budget at the entry, passed down to the loop.
func Index(objs [][]byte, l Limits) error {
	b := newBudget(l)
	for _, o := range objs {
		if err := step(b, o); err != nil {
			return err
		}
	}
	return nil
}

func step(b *Budget, o []byte) error { return b.Charge(int64(len(o))) }
