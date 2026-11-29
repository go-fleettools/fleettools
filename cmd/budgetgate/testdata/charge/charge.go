package charge

type Budget struct{ used int }

func (b *Budget) Charge(n int) error { b.used += n; return nil }

func after(b *Budget, n int) ([]byte, error) {
	buf := make([]byte, n) // site: allocated, then charged
	if err := b.Charge(n); err != nil {
		return nil, err
	}
	return buf, nil
}

func converted(b *Budget, n uint32) ([]byte, error) {
	buf := make([]byte, int(n)) // site 2: a conversion of a variable is still a variable
	return buf, b.Charge(int(n))
}

func before(b *Budget, n int) ([]byte, error) {
	if err := b.Charge(n); err != nil {
		return nil, err
	}
	return make([]byte, n), nil
}

func fixed(b *Budget, s string) ([]byte, error) {
	buf := make([]byte, len(s)) // bounded by what is already held: quiet
	return buf, b.Charge(len(s))
}
