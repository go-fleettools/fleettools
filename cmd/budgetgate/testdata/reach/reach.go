package reach

type evaluator struct{ work int }

func (e *evaluator) charge(n int) { e.work += n }

// Eval makes a fresh counter on every call.
func Eval(s string) int {
	ev := evaluator{}
	ev.charge(len(s))
	return ev.work
}

func Template(parts []string) {
	for _, p := range parts {
		Eval(p) // called in a loop: the counter restarts per part
	}
}

// once is made once and passed in: quiet.
func once(parts []string) {
	ev := &evaluator{}
	for _, p := range parts {
		ev.charge(len(p))
	}
}

func newEvaluator() *evaluator { return &evaluator{} }

func callsConstructorInLoop(parts []string) {
	for range parts {
		_ = newEvaluator() // site: the constructor call
	}
}

type tmpl struct{}

// A method of the same name as the function Eval: not the same callee.
func (tmpl) Eval(s string) int { return len(s) }
