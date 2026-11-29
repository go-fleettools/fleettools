package cfg

// Limits here is pure configuration: no counter, no charge method.
type Limits struct{ MaxBytes, MaxObjects int64 }

type Repo struct {
	Name   string
	Limits Limits
}

// F1: building per-repository configuration at start-up.
func Load(names []string) []Repo {
	var out []Repo
	for _, n := range names {
		out = append(out, Repo{Name: n, Limits: Limits{MaxBytes: 1 << 30, MaxObjects: 1 << 20}})
	}
	return out
}
