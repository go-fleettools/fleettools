package mutual

import "errors"

type Budget struct{ left int }

func NewBudget(n int) *Budget { return &Budget{left: n} }

func (b *Budget) Charge(n int) error {
	if n > b.left {
		return errors.New("budget exceeded")
	}
	b.left -= n
	return nil
}

type node struct{ kids []*node }

// parseExpr makes a fresh budget per node and recurses through parseTerm.
func parseExpr(n *node) error {
	b := NewBudget(1 << 20)
	if err := b.Charge(len(n.kids)); err != nil {
		return err
	}
	return parseTerm(n)
}

func parseTerm(n *node) error {
	for _, k := range n.kids {
		if err := parseExpr(k); err != nil {
			return err
		}
	}
	return nil
}
