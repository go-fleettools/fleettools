package withtest

type Limits struct{ MaxBytes, used int }

func (l *Limits) Charge(n int) bool { l.used += n; return l.used <= l.MaxBytes }

func Parse(b []byte, l *Limits) bool { return l.Charge(len(b)) }
