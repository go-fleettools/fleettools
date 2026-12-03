package srv

import (
	"net"
	"net/http"
)

type Limits struct{ MaxBytes int64 }
type Budget struct{ used, max int64 }

func newBudget(l Limits) *Budget       { return &Budget{max: l.MaxBytes} }
func (b *Budget) Charge(n int64) error { b.used += n; return nil }

// E1: one budget per connection (= per untrusted document), made at the entry.
func handle(c net.Conn, l Limits) {
	b := newBudget(l)
	_ = b.Charge(1)
	c.Close()
}

func Serve(ln net.Listener, l Limits) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(c, l)
	}
}

// E2: one budget per HTTP request through http.HandlerFunc.
func Handler(l Limits) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := newBudget(l)
		_ = b.Charge(r.ContentLength)
	})
}

// E3: one budget per push in a batch of independent pushes.
func ProcessBatch(pushes [][]byte, l Limits) {
	for _, p := range pushes {
		processPush(p, l)
	}
}

func processPush(p []byte, l Limits) {
	b := newBudget(l)
	_ = b.Charge(int64(len(p)))
}
