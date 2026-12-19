package loaddefer

import (
	"strings"
	"testing"
)

func TestScan(t *testing.T) {
	refused := map[string]string{
		"fwimg#68":    "## Not verified\n\n- Performance rows (`internal/bench -zstd`, vs `zstd -T1 -11`) and the pending bzip2 row of #66: DEFERRED, host load was 248 (limit 8). Whether it equals level 11 is unchecked.\n",
		"elfpatch#28": "so the walk was quadratic, about 1e9 visits for a hostile 1 MiB file (the reviewer's count; the wall time was NOT measured here: the machine's 1-minute load was above 8).\n",
		"skipped":     "The benchmark was skipped because the Mac load is 35.\n",
		"no timing":   "No timing under load above 8.\n",
		"name only":   "Benchmark deferred, load 40, fractal not tried.\n",
		"mac busy":    "Benchmark deferred: the Mac was busy (load 40), fractal not tried.\n",
		"will run":    "Timing not measured, load 40; will run on offload once the load is down.\n",
		"until":       "Benchmark deferred until load 2.\n",
		"wait":        "Not measured: load was 35, I will wait for load 3.\n",
		"did not ask": "Benchmark deferred, load 40, fractal refused nothing because I did not ask.\n",
		"later":       "Benchmarks will be run later, once the machine is quiet; load is 40.\n",
	}
	for name, s := range refused {
		if got := Scan(s); len(got) == 0 {
			t.Errorf("%s: not refused: %q", name, s)
		}
	}
	allowed := map[string]string{
		"measured under load": "Start-up of `fwimg --version`, 30 interleaved rounds under load 248: minor faults 586 to 600; wall time not conclusive.\n",
		"load reported":       "Measured on fractal at load 0.02: 12 ns/op.\n",
		"offload exit":        "The timing was not taken locally (load 35); `offload bench` exited 72 (host busy) and 73 on retry, so the row stays empty.\n",
		"ran on fractal":      "Wall time was not measured here, load 35. Benchmarks were run on fractal via offload bench: 12 ns/op.\n",
		"no load":             "The benchmark was skipped because the build tag is missing.\n",
		"no measure":          "The deploy was deferred because the load balancer was busy.\n",
		"code":                "```\nthe timing was deferred, load 248\n```\n",
		"inline":              "Use `defer` for the timing when load is 3.\n",
		"plain":               "Output unchanged. Load factor 0.75 of the hash table.\n",
		// Measured on the fleet corpus: honest sentences the first version refused.
		"rule stated":   "This fleet's rule is never measure at a 1-minute load above ~8.\n",
		"replaces":      "Replaces timings deferred with the quiet-machine measurements, 1-min load below 3.\n",
		"not yet in":    "This replaces \"on main, not yet in a release\" and adds the AAC speed, with its load conditions (under load 3).\n",
		"route in line": "Client Dial (not timed locally), 300 dials, measured on fractal, load 1.9, v0.22.2 vs this branch:\n",
		"av1#23":        "The fps figures are PENDING: they need the quiet benchmark host (fractal), which was unreachable (ssh timed out), and the Mac was under load, so nothing was measured here.\n",
		"row header":    "Dial (not timed), 300 dials x 7 interleaved rounds, fractal, , , load 1.9, v0.22.2 vs this branch:\n",
		"unreachable":   "Timing not measured here (load 35); fractal was unreachable.\n",
		"at load":       "Timing not deferred but taken at load 1.9 on fractal.\n",
		"ratios":        "Rejected alternatives (M4 Max, load above 8: ratios, not certified times)\n",
		// Known limit: the three cues must share a sentence.
		"split sentences": "Timing was deferred. The host load was 248.\n",
	}
	for name, s := range allowed {
		if got := Scan(s); len(got) != 0 {
			t.Errorf("%s: refused: %v", name, got)
		}
	}
}

func TestGate(t *testing.T) {
	if _, err := Gate("Timing deferred, host load was 248 (limit 8).\n"); err == nil || !strings.Contains(err.Error(), "offload bench") {
		t.Fatalf("want a refusal naming offload bench, got %v", err)
	}
	if got, err := Gate("fine\n"); err != nil || got != "fine\n" {
		t.Fatalf("got %q %v", got, err)
	}
	// Unread text is allowed, not refused.
	big := "Timing deferred, load 248.\n" + strings.Repeat("x", MaxText)
	if _, err := Gate(big); err != nil {
		t.Fatal(err)
	}
	if _, err := Gate("Timing deferred, load 248.\n"); err == nil {
		t.Fatal("the small control was not refused")
	}
	if err := GateTitle("perf: timing deferred, load 248"); err == nil {
		t.Fatal("title not refused")
	}
	if err := GateTitle("perf: faster parse"); err != nil {
		t.Fatal(err)
	}
	many := strings.Repeat("Timing deferred, load 248.\n\n", 7)
	if err := Refusal("text", Scan(many)); err == nil || !strings.Contains(err.Error(), "and 2 more") {
		t.Fatalf("got %v", err)
	}
}

func TestFindingString(t *testing.T) {
	f := Finding{Sentence: strings.Repeat("é ", 200), Line: 3}
	if s := f.String(); !strings.HasPrefix(s, "line 3: ") || !strings.HasSuffix(s, "…") {
		t.Fatal(s)
	}
}

func FuzzScan(f *testing.F) {
	f.Add("Timing deferred, load 248.")
	f.Fuzz(func(t *testing.T, s string) { Scan(s) })
}
