// Package shapes holds every form that gives ref.owner a value.
package shapes

type ref struct {
	file, owner string
	line        int
}

type outer struct {
	ref
	n int
}

// other has a field of the same name, which is not the one asked about.
type other struct{ owner string }

type count struct{ n int }

func selector(r *ref) {
	r.owner = "a"
	(r.owner) += "b"
	r.file, r.owner = "f", "c"
}

func keyed() ref { return ref{owner: "k", line: 1} }

func positional() ref { return ref{"f", "p", 2} }

func elided() []*ref { return []*ref{{"f", "e", 3}} }

func omitted() ref { return ref{file: "f"} }

func promoted() outer { return outer{owner: "q"} }

func embedded() outer { return outer{n: 1} }

func declared() (named ref) {
	var v ref
	p := new(ref)
	a := [2]ref{v}
	_, _ = p, a
	return
}

func pointed() *string {
	var r = keyed()
	for _, r.owner = range []string{"z"} {
	}
	return &r.owner
}

func unrelated() {
	o := other{"no"}
	o.owner = "no"
	c := count{}
	c.n++
}
