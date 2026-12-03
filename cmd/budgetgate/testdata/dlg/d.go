package dlg

import (
	"encoding/json"
	"errors"
)

type Budget struct{ left int }

func NewBudget(n int) *Budget { return &Budget{left: n} }

func (b *Budget) Charge(n int) error {
	if n > b.left {
		return errors.New("budget exceeded")
	}
	b.left -= n
	return nil
}

// Decoder is the correct shape: ONE budget per document, at the entry.
// It delegates to a field's method of the same name: not recursion.
type Decoder struct{ dec *json.Decoder }

func (d *Decoder) Decode(v any) error {
	b := NewBudget(1 << 20)
	if err := b.Charge(1); err != nil {
		return err
	}
	return d.dec.Decode(v)
}
