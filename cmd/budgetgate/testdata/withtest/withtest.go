package withtest

type Limits struct{ MaxBytes int }

func Parse(b []byte, l Limits) bool { return len(b) <= l.MaxBytes }
