package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounds on what a child's stderr may make this tool do. stderr is untrusted
// data: the binary under measurement can print anything, any amount of it.
const (
	maxStderr    = 4 << 20 // bytes kept from one run; more is refused, not truncated
	maxLine      = 4096    // bytes in one line; bufio.Scanner refuses a longer one
	maxLines     = 200000  // lines read from one run
	maxInitLines = 20000   // inittrace lines accepted from one run
	maxCount     = 1 << 48 // largest bytes or allocs value accepted, so sums cannot overflow
	maxPkgLen    = 1024
)

// Init is one inittrace line.
type Init struct {
	Pkg    string
	Clock  float64 // ms of wall clock
	Bytes  uint64
	Allocs uint64
}

// parseLine reads one stderr line in the format documented in
// https://pkg.go.dev/runtime (Environment Variables, GODEBUG inittrace=1):
//
//	init # @# ms, # ms clock, # bytes, # allocs
//
// where "init #" is the package, "@# ms" the start relative to program start,
// "# clock" the wall time of the initialization, "# bytes" the heap memory
// allocated and "# allocs" the number of heap allocations.
//
// The record may follow an unterminated write of the init functions on the same
// line. A line that does not look like one (it has neither the " ms clock, "
// marker, nor both the "init " prefix and the " allocs" suffix; a marker without
// the suffix is half a record split by another write and is an error)
// is somebody else's output and is ignored: ok is false and err nil. A line
// that DOES look like one and cannot be read -- wrong shape, a negative, NaN
// or overflowing number -- is an error, because a package silently dropped
// from the gate is a rise nobody sees.
func parseLine(line string) (in Init, ok bool, err error) {
	// The marker is tested BEFORE the shape: the runtime writes a record in six
	// separate writes (runtime/proc.go doInit1), so another goroutine's write can
	// split it, and a line that carries the marker but not the ending is half a
	// record -- refused, never dropped.
	if !strings.Contains(line, " ms clock, ") {
		return Init{}, false, nil
	}
	if !strings.HasSuffix(line, " allocs") {
		return Init{}, false, fmt.Errorf("inittrace marker without a complete record in %q", clip(line))
	}
	if !strings.HasPrefix(line, "init ") {
		// The runtime writes a package's trace line right after its init
		// functions return, so an unterminated write of theirs on stderr is glued
		// in front of it. The record is searched for; a marker and no record is
		// refused, never dropped.
		if i := gluedStart(line); i >= 0 {
			if in, ok, err := parseLine(line[i:]); ok && err == nil {
				return in, true, nil
			}
		}
		return Init{}, false, fmt.Errorf("inittrace marker without a readable record in %q", clip(line))
	}
	f := strings.Fields(line)
	if len(f) != 11 || f[3] != "ms," || f[5] != "ms" || f[6] != "clock," || f[8] != "bytes," || f[10] != "allocs" || !strings.HasPrefix(f[2], "@") {
		return Init{}, false, fmt.Errorf("malformed inittrace line %q", clip(line))
	}
	if len(f[1]) > maxPkgLen {
		return Init{}, false, fmt.Errorf("package name of %d bytes in %q", len(f[1]), clip(line))
	}
	for _, r := range f[1] {
		if r == utf8.RuneError || !unicode.IsGraphic(r) {
			return Init{}, false, fmt.Errorf("package name with a control or invalid byte in %q", clip(line))
		}
	}
	if _, err := ms(f[2][1:]); err != nil {
		return Init{}, false, fmt.Errorf("start time in %q: %v", clip(line), err)
	}
	clock, err := ms(f[4])
	if err != nil {
		return Init{}, false, fmt.Errorf("clock in %q: %v", clip(line), err)
	}
	b, err := count(f[7])
	if err != nil {
		return Init{}, false, fmt.Errorf("bytes in %q: %v", clip(line), err)
	}
	a, err := count(f[9])
	if err != nil {
		return Init{}, false, fmt.Errorf("allocs in %q: %v", clip(line), err)
	}
	return Init{Pkg: f[1], Clock: clock, Bytes: b, Allocs: a}, true, nil
}

// gluedStart returns the index of the "init " that opens the record at the end
// of line, or -1. The record is "init PKG @T ms, C ms clock, ..." and PKG holds
// no space, so the record is located from the LAST marker by stepping back over
// four spaces (C, "ms,", "@T", PKG): one candidate, linear in the line.
func gluedStart(line string) int {
	end := strings.LastIndex(line, " ms clock, ") // the caller saw the marker
	for k := 0; k < 4 && end >= 0; k++ {
		end = strings.LastIndexByte(line[:end], ' ')
	}
	// line[end+1:] starts at PKG; "init " must sit right before it. With fewer
	// than four spaces end is -1 and line[:0] holds no "init ".
	if !strings.HasSuffix(line[:end+1], "init ") {
		return -1
	}
	return end + 1 - len("init ")
}

func clip(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

// ms parses a duration in milliseconds: finite and not negative.
func ms(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e12 {
		return 0, fmt.Errorf("%q out of range", s)
	}
	return v, nil
}

// count parses an unsigned decimal; ParseUint refuses a sign, so a negative is
// an error, and the cap keeps any sum of maxInitLines values from overflowing.
func count(s string) (uint64, error) {
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if v > maxCount {
		return 0, fmt.Errorf("%q out of range", s)
	}
	return v, nil
}

// parseStderr reads every inittrace line of one run, within the bounds above.
func parseStderr(r io.Reader) ([]Init, error) {
	lr := &io.LimitedReader{R: r, N: maxStderr + 1}
	sc := bufio.NewScanner(lr)
	sc.Buffer(make([]byte, 0, 4096), maxLine)
	var out []Init
	var lines int
	for sc.Scan() {
		lines++
		if lines > maxLines {
			return nil, fmt.Errorf("more than %d stderr lines", maxLines)
		}
		// No running byte total here: lr bounds the bytes read, checked below.
		in, ok, err := parseLine(sc.Text())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if len(out) == maxInitLines {
			return nil, fmt.Errorf("more than %d inittrace lines", maxInitLines)
		}
		out = append(out, in)
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, fmt.Errorf("a stderr line is longer than %d bytes", maxLine)
		}
		return nil, err
	}
	// The scanner strips CR and LF, so counting its lines under-counts: the
	// bytes actually read are the measure.
	if lr.N <= 0 {
		return nil, fmt.Errorf("more than %d bytes of stderr", maxStderr)
	}
	return out, nil
}

// Row is one package over all rounds.
type Row struct {
	Pkg       string
	Clock     float64 // median over the rounds that printed it
	Allocs    uint64  // the maximum over the rounds: the value the gate reads
	AllocsMin uint64  // the minimum over the rounds (every package is in every round)
	Bytes     uint64  // the maximum over the rounds
}

// Varies reports whether allocations differed between rounds.
func (r Row) Varies() bool { return r.Allocs != r.AllocsMin }

// aggregate folds the rounds into one row per package plus a total, rows
// sorted by median clock, largest first (name breaks ties).
//
// A package seen in some rounds but not in all is an error: the set of packages
// with init work does not change between runs of one binary, so one that comes
// and goes is a record torn by another write (or a binary that is not
// deterministic), and a minimum taken over a missing round would be 0.
func aggregate(rounds [][]Init) (rows []Row, total Row, err error) {
	type acc struct {
		clocks        []float64
		max, min, byt uint64
		seen          int
	}
	per := map[string]*acc{}
	var totalClock []float64
	var tAllocs, tBytes []uint64
	for _, round := range rounds {
		sum := map[string]Init{}
		var tc float64
		var ta, tb uint64
		for _, in := range round {
			s := sum[in.Pkg]
			s.Pkg = in.Pkg
			s.Clock += in.Clock
			s.Bytes += in.Bytes
			s.Allocs += in.Allocs
			sum[in.Pkg] = s
			tc += in.Clock
			ta += in.Allocs
			tb += in.Bytes
		}
		totalClock = append(totalClock, tc)
		tAllocs = append(tAllocs, ta)
		tBytes = append(tBytes, tb)
		for pkg, s := range sum {
			a := per[pkg]
			if a == nil {
				a = &acc{min: math.MaxUint64}
				per[pkg] = a
			}
			a.clocks = append(a.clocks, s.Clock)
			a.max = max(a.max, s.Allocs)
			a.min = min(a.min, s.Allocs)
			a.byt = max(a.byt, s.Bytes)
			a.seen++
		}
	}
	var partial []string
	for pkg, a := range per {
		if a.seen < len(rounds) {
			partial = append(partial, fmt.Sprintf("%q is in %d of %d rounds", clip(pkg), a.seen, len(rounds)))
		}
		rows = append(rows, Row{Pkg: pkg, Clock: median(a.clocks), Allocs: a.max, AllocsMin: a.min, Bytes: a.byt})
	}
	if len(partial) > 0 {
		sort.Strings(partial)
		return nil, Row{}, fmt.Errorf("the init trace differs between rounds (a record torn by another write on stderr, or a binary whose init work is not deterministic): %s", clip(strings.Join(partial, "; ")))
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Clock != rows[j].Clock {
			return rows[i].Clock > rows[j].Clock
		}
		return rows[i].Pkg < rows[j].Pkg
	})
	total = Row{Pkg: "total", Clock: median(totalClock), Allocs: maxOf(tAllocs), AllocsMin: minOf(tAllocs), Bytes: maxOf(tBytes)}
	return rows, total, nil
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func maxOf(v []uint64) (m uint64) {
	for _, x := range v {
		m = max(m, x)
	}
	return m
}

func minOf(v []uint64) uint64 {
	m := v[0]
	for _, x := range v {
		m = min(m, x)
	}
	return m
}
