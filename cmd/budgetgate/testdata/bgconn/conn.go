package conn

type Limits struct{ MaxBytes int64 }

type Budget struct{ used, max int64 }

func (b *Budget) Charge(n int64) error { b.used += n; return nil }

type Result struct{ lim Limits }

// B1: real connectivity.go:87 shape: a fresh budget per check, method helper.
func (r *Result) connBudget() *Budget { return &Budget{max: r.lim.MaxBytes} }

func (r *Result) CheckConnectivity(tips []string) error {
	b := r.connBudget()
	for range tips {
		if err := b.Charge(1); err != nil {
			return err
		}
	}
	return nil
}

// B2: the check called per tip from a loop (method call, so name m:).
func (r *Result) CheckAll(tips []string) {
	for _, t := range tips {
		_ = r.CheckConnectivity([]string{t})
	}
}
