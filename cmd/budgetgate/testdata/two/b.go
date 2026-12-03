package two

type Budget struct{}

func a(xs []int) {
	for range xs {
		_ = Budget{}
	}
}
