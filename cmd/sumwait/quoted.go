package main

import "fmt"

// splitQuoted is cmd/internal/quoted.Split of Go 1.27.4, which cmd/go uses to
// read $GOFLAGS (src/cmd/go/internal/base/goflags.go:41). The refusals must see
// the words go sees: strings.Fields turns `"-modfile=x"` into one word that
// starts with a quote, which go reads as -modfile=x.
//
// Copyright 2017 The Go Authors. All rights reserved. Use of this source code
// is governed by a BSD-style license (https://go.dev/LICENSE).
//
// Quotes are accepted around a whole word only; there is no unescaping.
func splitQuoted(s string) ([]string, error) {
	var f []string
	for len(s) > 0 {
		for len(s) > 0 && isSpaceByte(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if s[0] == '"' || s[0] == '\'' {
			quote := s[0]
			s = s[1:]
			i := 0
			for i < len(s) && s[i] != quote {
				i++
			}
			if i >= len(s) {
				return nil, fmt.Errorf("unterminated %c string", quote)
			}
			f = append(f, s[:i])
			s = s[i+1:]
			continue
		}
		i := 0
		for i < len(s) && !isSpaceByte(s[i]) {
			i++
		}
		f = append(f, s[:i])
		s = s[i:]
	}
	return f, nil
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}
