package recself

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

type Parser struct{}

// parse makes a fresh budget per node and calls itself on its own receiver.
func (p *Parser) parse(n *node) error {
	b := NewBudget(1 << 20)
	if err := b.Charge(len(n.kids)); err != nil {
		return err
	}
	for _, k := range n.kids {
		if err := p.parse(k); err != nil {
			return err
		}
	}
	return nil
}
