package main

import (
	"go/parser"
	"go/types"
	"testing"
)

// A platform window back-end converts between coordinate spaces: AppKit frames
// are measured from the bottom-left, so keeping a window's top edge fixed adds
// the frame's height to its origin. That is not layout and passes; the same
// sum over a toolkit geometry, a mismatched pair or an app-side struct is still
// layout and is still refused.
func TestCoordinateSpaceFlipOfAPlatformFrameIsNotLayout(t *testing.T) {
	wantAt(t, tkHead+`type nsPoint struct{ X, Y float64 }
type nsSize struct{ W, H float64 }
type nsRect struct {
	Origin nsPoint
	Size   nsSize
}

// the frame's size is fed from a toolkit metric, so without the rule every
// sum over it would be read as layout
func mk() nsRect { return nsRect{Size: nsSize{W: toolkit.StatusbarH, H: toolkit.StatusbarH}} }

func Top(old nsRect) float64 { return old.Origin.Y + old.Size.H }

func Right(old nsRect) float64 { return old.Size.W + old.Origin.X }

func TopLeft(old nsRect) nsPoint {
	return nsPoint{X: old.Origin.X, Y: old.Origin.Y + old.Size.H}
}
`)
}

func TestLayoutSumsAreStillCaughtNextToAFlip(t *testing.T) {
	wantAt(t, tkHead+`type nsPoint struct{ X, Y float64 }
type nsSize struct{ W, H float64 }
type nsRect struct {
	Origin nsPoint
	Size   nsSize
}

func mk() nsRect { return nsRect{Size: nsSize{W: toolkit.StatusbarH, H: toolkit.StatusbarH}} }

// only a SUM is a far edge
func Sub(old nsRect) float64 { return old.Origin.Y - old.Size.H } // WANT layout-arithmetic

// a toolkit rectangle's far edge is layout
func Far(r toolkit.Rect) int { return r.X + r.W } // WANT layout-arithmetic

// an origin plus the OTHER axis' extent is not a frame edge
func Mixed(old nsRect) float64 { return old.Origin.Y + old.Size.W + toolkit.StatusbarH } // WANT layout-arithmetic

// two different frames are not one frame's edge
func Two(a, b nsRect) float64 { return a.Origin.Y + b.Size.H + float64(toolkit.StatusbarH) } // WANT layout-arithmetic

// placing a child by adding a toolkit metric to a frame's origin
func Place(old nsRect) float64 { return old.Origin.Y + toolkit.StatusbarH } // WANT layout-arithmetic

// the flip does not excuse what is added to it
func Pad(old nsRect) float64 { return old.Origin.Y + old.Size.H + float64(toolkit.StatusbarH) } // WANT layout-arithmetic
`)
}

func TestFlipOverAToolkitGeometryIsStillLayout(t *testing.T) {
	wantAt(t, tkHead+`type frame struct {
	Origin toolkit.Rect
	Size   toolkit.Rect
}

func Edge(f frame) int { return f.Origin.Y + f.Size.H } // WANT layout-arithmetic
`)
}

func TestNativeEdgeRefusesWhatIsNotAFrameEdge(t *testing.T) {
	for _, c := range []struct {
		src, outer string
		ok         bool
	}{
		{"f.Origin.Y", "Origin", true},
		{"(f.Size.Width)", "Size", true},
		{"f.Size.Height", "Size", true},
		{"f.Origin.X", "Origin", true},
		{"f", "Origin", false},               // not a selector
		{"f.Y", "Origin", false},             // no frame in the middle
		{"f.Size.H", "Origin", false},        // the wrong outer field
		{"f.Origin.Z", "Origin", false},      // not an axis
		{"f.Origin.W", "Origin", false},      // a dimension on an origin
		{"f.Size.X", "Size", false},          // an axis on a size
		{"g().Origin.Y", "Origin", true},     // any base expression, compared by text
		{"f.Origin.Origin", "Origin", false}, // not an axis
	} {
		e, err := parser.ParseExpr(c.src)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, ok := nativeEdge(e, c.outer); ok != c.ok {
			t.Errorf("nativeEdge(%q, %q) = %v, want %v", c.src, c.outer, ok, c.ok)
		}
	}
}

func TestPlatformFrameKinds(t *testing.T) {
	a := &analyzer{}
	own := types.NewPackage("example.com/native", "native")
	st := types.NewStruct(nil, nil)
	frame := types.NewNamed(types.NewTypeName(0, own, "Rect", nil), st, nil)
	named := func(pkg *types.Package, u types.Type) types.Type {
		return types.NewNamed(types.NewTypeName(0, pkg, "T", nil), u, nil)
	}
	for _, c := range []struct {
		name string
		t    types.Type
		want bool
	}{
		{"nil", nil, false},
		{"platform struct", frame, true},
		{"pointer to it", types.NewPointer(frame), true},
		{"unnamed", types.Typ[types.Int], false},
		{"named without a package", types.NewNamed(types.NewTypeName(0, nil, "E", nil), st, nil), false},
		{"named non-struct", named(own, types.Typ[types.Int]), false},
		{"toolkit geometry", named(types.NewPackage(toolkitPath, "toolkit"), st), false},
		{"image geometry", named(types.NewPackage("image", "image"), st), false},
	} {
		if got := a.platformFrame(c.t); got != c.want {
			t.Errorf("%s: platformFrame = %v, want %v", c.name, got, c.want)
		}
	}
}
