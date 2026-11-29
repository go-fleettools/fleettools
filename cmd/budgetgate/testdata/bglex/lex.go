package lex

import "sync"

// A lexer, nothing to do with budgets: consumeRune is a lexer verb.
type Lexer struct {
	src string
	pos int
}

func (l *Lexer) consumeRune() { l.pos++ }

func Lines(lines []string) int {
	n := 0
	for _, line := range lines {
		lx := &Lexer{src: line}
		lx.consumeRune()
		n += lx.pos
	}
	return n
}

type RateLimits struct{ PerSecond int }

var once = sync.OnceValue(func() *RateLimits { return new(RateLimits) })
