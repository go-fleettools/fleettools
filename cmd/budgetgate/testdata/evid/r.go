package evid

// Reader is a buffered reader, not a budget: Consume compares against a buffer
// capacity field.
type Reader struct {
	buf    []byte
	off    int
	bufCap int
}

func (r *Reader) Consume(n int) {
	if r.off+n > r.bufCap {
		r.off = 0
	}
	r.off += n
}

func ReadAll(files [][]byte) {
	for _, f := range files {
		r := &Reader{buf: f, bufCap: len(f)}
		r.Consume(1)
	}
}
