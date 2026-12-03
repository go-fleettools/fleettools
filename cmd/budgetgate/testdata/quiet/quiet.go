package quiet

import "net/http"

type Limits struct{ MaxWork int }

type Budget struct{ used int }

func (b *Budget) Charge(n int) error { b.used += n; return nil }

type Env struct {
	Limits Limits
	Work   *int
}

type command struct{ RunE func() error }

// threaded passes ONE counter to every Env: quiet.
func threaded(l Limits, items []string) {
	used := 0
	for range items {
		_ = &Env{Limits: l, Work: &used}
	}
}

// entries are made once per command or request: quiet.
func entries() {
	_ = command{RunE: func() error { var b Budget; return b.Charge(1) }}
	var c command
	c.RunE = func() error { b := Budget{}; return b.Charge(1) }
	http.HandleFunc("/", func(http.ResponseWriter, *http.Request) { _ = &Budget{} })
}

func waived(items []string) {
	for range items {
		//budgetgate:ok each item is its own document
		_ = &Budget{}
	}
}

// the init and the condition of a loop run once: quiet.
func inInit() {
	for b := (&Budget{}); b != nil; b = nil {
	}
	_ = []int{1}
	_ = renew(1)
}

func renew(int) int { return 0 }

// once, outside any loop: quiet.
func once() *Budget { return &Budget{} }
