package fixture

import (
	"fmt"
	"os"
	"testing"
)

// init prints what a careless package-level setup prints: a word that looks
// like a benchmark name, without a newline. In the test list it is glued to
// the first test name, which then reads as a benchmark and is dropped.
func init() {
	if os.Getenv("FIXTURE_GLUE") != "" {
		fmt.Print("BenchmarkSetup")
	}
}

func TestOne(t *testing.T) {
	if os.Getenv("FIXTURE_FAIL") == "TestOne" {
		t.Fatal("asked to fail")
	}
	t.Run("sub", func(t *testing.T) {})
}

// TestTwo logs text shaped like another test's result line, as a test of a
// test-output parser does: it must not be counted as a result.
func TestTwo(t *testing.T) { t.Log("parser input was --- FAIL: TestOther (0.00s)") }

func TestThree(t *testing.T) {
	if os.Getenv("FIXTURE_FAIL") == "TestThree" {
		t.Fatal("asked to fail")
	}
}

func TestSkipped(t *testing.T) { t.Skip("on purpose") }

func TestReadsData(t *testing.T) {
	// A relative path: it resolves only if the working directory is the
	// package directory, which is what --dir is for.
	if _, err := os.Stat("data.txt"); err != nil {
		t.Fatal(err)
	}
}

// TestÉté has a non-ASCII name: Go lists it, and \w in a regexp would not match it.
func TestÉté(t *testing.T) {}

// TestNoNewline prints without a final newline, so the "--- PASS" line that
// follows it may start mid-line.
func TestNoNewline(t *testing.T) { fmt.Print("partial output") }

func Example() {
	fmt.Println("hello")
	// Output: hello
}

func FuzzSeed(f *testing.F) {
	f.Add("seed")
	f.Fuzz(func(t *testing.T, s string) {})
}

func BenchmarkNothing(b *testing.B) {
	for i := 0; i < b.N; i++ {
	}
}
