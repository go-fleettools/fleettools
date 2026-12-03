package lex2

// Lexer is an ordinary tokenizer; consume advances by n runes.
type Lexer struct {
	src []rune
	pos int
}

func (l *Lexer) consume(n int) bool {
	if l.pos+n > len(l.src) {
		return false
	}
	l.pos += n
	return true
}

// LexAll tokenizes many independent files: one lexer per file is correct.
func LexAll(files []string) {
	for _, f := range files {
		l := &Lexer{src: []rune(f)}
		l.consume(1)
	}
}
