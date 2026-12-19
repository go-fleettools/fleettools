package main

import "testing"

// The guards below stop an index panic; a recover wrapper turns a panic into an
// assertion, so a mutant that drops a guard fails by assertion and not by luck.

func TestR26GuardsDoNotPanic(t *testing.T) {
	t.Run("flowScalarStart empty prefix", func(t *testing.T) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("flowScalarStart(\"\") panicked: %v", r)
			}
		}()
		if !flowScalarStart("", false) {
			t.Error("flowScalarStart(\"\") = false, want true")
		}
	})
	t.Run("yamlCommentCut unclosed quote", func(t *testing.T) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("yamlCommentCut panicked: %v", r)
			}
		}()
		for _, l := range []string{`"a # b`, `k: 'a # b`, `'a`} {
			if got := yamlCommentCut(l); got != -1 {
				t.Errorf("yamlCommentCut(%q) = %d, want -1", l, got)
			}
		}
	})
}
