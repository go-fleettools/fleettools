package loop

type Limits struct{ MaxWork int }

type Budget struct{ used int }

func (b *Budget) Charge(n int) error { b.used += n; return nil }

type Env struct {
	Limits Limits
	Work   *int
}

func perItem(items []string) {
	for range items {
		b := &Budget{} // site 1: a fresh budget per item
		_ = b
	}
}

func perCallback(items []string, each func(func() error)) {
	each(func() error {
		var b Budget // site 2
		return b.Charge(1)
	})
}

func imported(items []string) {
	for range items {
		_ = lib.Limits{MaxWork: 1} // site 4: a type from another package, named like a budget
	}
}

func plannerShape(l Limits, items []string) {
	env := func() *Env { return &Env{Limits: l} } // site 3: no shared counter
	for range items {
		_ = env()
	}
}
