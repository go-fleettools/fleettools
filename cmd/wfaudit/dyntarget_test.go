package main

import "testing"

func TestDynamicTarget(t *testing.T) {
	cases := []struct {
		script string
		want   bool
	}{
		{`export A=1`, false},
		{`export -n A B="x y" C='z'`, false},
		{`declare -r A=$(date)`, false},
		{`read -r line`, false},
		{`printf -v A '%s' x`, false},
		{`export A=1; echo ok`, false},
		{`export A=1 && echo ok`, false},
		{`export`, false},
		{`echo hello`, false},
		{`export "$k=$v"`, true},
		{`declare "$k=$v"`, true},
		{`printf -v "${k}VER" x`, true},
		{`export "${t}VER=1"`, true},
		{`export GO''VER=1`, true},
		{`export A$b=1`, true},
		{`export A=1 "$k=$v"`, true},
		{`readonly $name`, true},
		{`typeset ${n}=1`, true},
		{"export A=1\nexport \"$k=1\"", true},
		{`read -r "$k"`, true},
		{`local $x`, true},
		// printf -v stops after its NAME, so only the name-ends-at-the-literal
		// check sees what follows the name: each terminator below is accepted,
		// anything else glued to the name is dynamic.
		{`printf -v A$b x`, true},
		{`printf -v GO''VER x`, true},
		{`printf -v A"$b" x`, true},
		{"printf -v A\tx", false},
		{"printf -v A\nx", false},
		{`printf -v A;x`, false},
		{`printf -v A&x`, false},
		{`printf -v A|x`, false},
		{`printf -v A)`, false},
	}
	for _, c := range cases {
		if got := dynamicTarget(c.script); got != c.want {
			t.Errorf("dynamicTarget(%q) = %v, want %v", c.script, got, c.want)
		}
		if _, d := scanScript(c.script); c.want && !d {
			t.Errorf("scanScript(%q) did not raise the danger flag", c.script)
		}
	}
}
