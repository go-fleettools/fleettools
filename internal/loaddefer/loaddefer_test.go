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
		// Review of fleettools#621: excuses are local to the deferral.
		"quiet last week": "Benchmark taken at load 1.9 last week, deferred now, load 40.\n",
		"target and load": "Benchmark deferred until the machine is at load 2; load is 40.\n",
		"replaces other":  "Benchmark deferred, host load 40; the new kernel replaces the scalar loop.\n",
		"instead of":      "Performance row deferred, load 248, instead of publishing a noisy number.\n",
		"need fractal":    "Timing deferred, load 40: the ns/op figures need fractal.\n",
		"expect exit":     "Timing deferred, load 40, tried nothing on fractal, exit 72 is what I expect.\n",
		"other paragraph": "Benchmark deferred, host load 248.\n\nTests were run on fractal, green.\n",
		"tests not bench": "Benchmark deferred, host load 248. Tests were run on fractal, green.\n",
		"colon load":      "Benchmark deferred: load: 248.\n",
		"because of load": "Benchmark deferred because of load.\n",
		"overloaded":      "I did not benchmark: the machine is overloaded.\n",
		"semicolon":       "DEFERRED; host load was 248, so the benchmark was skipped.\n",
		"no timing 1":     "No timing under load above 8.\n",
		"hoped route":     "Timing deferred, load 40; if fractal is busy I will wait.\n",
		"arch":            "arm64 not measured (host load above 8).\n",
		"bare ns/op":      "Timing deferred, load 40; 12 ns/op on the old kernel.\n",
		"replaces comma":  "Replaces the scalar loop, timing deferred (load 40).\n",
		"target below":    "End-to-end timing at load below 8 is pending and goes on #35.\n",
		"load1":           "Timing against macOS was deferred: reported load1 15.78.\n",
		"tilde":           "Timing deferred (load ~18).\n",
		"exit far":        "Timing deferred, load 40; exit 72, which I read about, and fractal is far.\n",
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
		// Review of fleettools#621: negations and descriptions.
		"docs#61":       "It replaces the earlier 4.2 ms on a loaded machine sentence and the not measured yet line in the v0.16.0 paragraph.\n",
		"integrate#27":  "Timings (the deferred re-measurement of the three rows, load 5.0 to 6.7, gate 8, valid; all 42 rows re-recorded): every row is faster than SciPy.\n",
		"not deferred":  "The benchmark was not deferred although host load was 40.\n",
		"none deferred": "No measurement was deferred because of host load.\n",
		"none skipped":  "Benchmarks ran under load 40 and none were skipped.\n",
		"never skipped": "Adds a gate: a benchmark is never skipped because of machine load.\n",
		"now done":      "The measurement pending since load was 248 is now done: 12 ns/op.\n",
		"not by unit":   "Performance under load is not measured by this unit test.\n",
		"deferred load": "perf: avoid deferred load of 16 pages\n",
		"load balancer": "Timing skipped: the load balancer was removed.\n",
		"low reading":   "Timing deferred; load 1.9 on the quiet host.\n",
		"answer then":   "Timing not measured here (load 35); fractal was unreachable.\n",
		"bench exit":    "Benchmark deferred, load 40.\n`offload bench` exited 72 (busy).\n",
		"fractal bench": "- Benchmark deferred (load 40), then measured on fractal: 12 ns/op.\n",
		// A negation that ends at a colon, parenthesis or dash does not reach the route.
		"colon then on":  "Benchmark not run here (load 40): on fractal 12 ns/op.\n",
		"dash then on":   "Benchmark not run here, load 40 - on fractal 12 ns/op.\n",
		"emdash then on": "Benchmark not run here, load 40 \u2014 on fractal 12 ns/op.\n",
		"paren then on":  "Timing not measured on the Mac (load 40) on fractal 12 ns/op.\n",
		"times out":      "Not run: the CI gates; one times out under load, unrelated to this change.\n",
		"not refbench":   "Interleaved at load 18 (indicative, not the refbench run): 162 -> 88 ns/element.\n",
		// Review of #624: texts that report a measurement are not deferrals.
		"no speed regression": "The A/B ran on fractal while the Mac sat at load 40: no speed regression.\n",
		"no speed change":     "Ran the comparison on fractal, the Mac being under heavy load: no speed change.\n",
		"no comparison need":  "No comparison with main is needed under heavy load: the change is a comment.\n",
		"times is a count":    "The flaky test failed 3 times under load and was skipped.\n",
	}
	for name, s := range allowed {
		if got := Scan(s); len(got) != 0 {
			t.Errorf("%s: refused: %v", name, got)
		}
	}
}

// Second review of fleettools#621: a negation never crosses punctuation, and
// every wording the refusal recommends passes.
func TestScanReviews(t *testing.T) {
	refused := []string{
		// Fourth review: a test report is no performance result, exit 0 is no failure.
		"Benchmark deferred (load 40). Full suite green via offload (Go 1.27.5), coverage 100.0%.\n",
		"Not benchmarked (load 40). Suite ok on fractal, 100.0 % of statements.\n",
		"Timing not measured here, load 248. Full suite on offload-ccdps-9 (Go 1.27.5): ok, 342.615 s, coverage 100.0 % of statements.\n",
		"Timing deferred, load 40. Mutsweep through offload: 0 survivors, 4 GiB limit.\n",
		"Benchmark deferred, load 40. offload test exited 0.\n",
		"Benchmark deferred, load 40. offload bench exited 0.\n",
		"Benchmark deferred, load 40. `offload bench` ran the tests.\n",
		"No numbers pending a quiet host, load 40.\n",
		"No benchmark numbers pending a quiet host, load 40.\n",
		// Third review: a route that is named, planned or itself deferred answers nothing.
		"Benchmarks on fractal deferred (load 40).\n",
		"Benchmarks on fractal are pending: load 40.\n",
		"Benchmarks on fractal skipped, the Mac was at load 40.\n",
		"Benchmark deferred (load 40); benchmarks on fractal to follow.\n",
		"Benchmark deferred, load 40. Numbers from fractal are still to come.\n",
		"Benchmark deferred, load 40. TODO: numbers from fractal.\n",
		"Benchmark deferred, load 40. Numbers on fractal are missing.\n",
		"Benchmark deferred, load 40. Run it on fractal later: 12 ns/op expected.\n",
		"Benchmark deferred, load 40. Fractal: 12 ns/op, pending.\n",
		"Benchmark deferred, load 40. Fractal timings to be added.\n",
		// Third review: a conjunction ends a negation.
		"Not measured and deferred, load 40.\n",
		"Not benchmarked so deferred, load 40.\n",
		"Could not benchmark and skipped it, host load 40.\n",
		"Not measured yet pending a quiet machine, load 40.\n",
		// Third review: a load target with a verb.
		"The benchmark is deferred until the load drops below 8.\n",
		"The benchmark is deferred until load falls to 3.\n",
		// Third review: arm64 has a route (the arm runner), so it is not excused.
		"No offload host runs arm64 code, so the benchmark is deferred until load 2.\n",
		"No fractal run is possible for arm64: benchmark deferred, load 40.\n",
		"Not measured, deferred (load 40).\n",
		"No benchmark numbers: deferred, load 40.\n",
		"No timings yet, pending a quiet machine (load 40).\n",
		"Wall time not measured, postponed: host load 40.\n",
		"Not measured (load 40).\n",
		"Benchmark: deferred, load 40.\n",
		"Benchmark deferred, load 40, not on fractal.\n",
		"The new kernel replaces the scalar loop (benchmark deferred, load 40).\n",
		"This removes the old path and the timing is deferred, load 40.\n",
		"Benchmark deferred because the load was 40 when it was run.\n",
		"Last month benchmarks were run on fractal. The timing of this change is deferred, load 40.\n",
		"Benchmark left out, load 40.\n",
		"Benchmarks omitted: load 40.\n",
		"Timing TBD, load 40.\n",
		"Benchmark deferred, load 40. I expect fractal to exit 72 later.\n",
		"Benchmark deferred, load 40. Need benchmarks on fractal.\n",
		// Sixth review: a route named as NOT used answers nothing, whatever figure
		// stands beside it.
		"Benchmark deferred (load 40). fractal was not tried, 12 ns/op on the Mac.\n",
		"Benchmark deferred (load 40). Never measured on fractal, 12 ns/op on the old kernel.\n",
		"Benchmark deferred (load 40). Nothing was run on fractal, 12 ns/op from last week.\n",
		"Benchmark deferred (load 40). 12 ns/op on the Mac, not on fractal.\n",
		"Benchmark deferred (load 40). offload was not used, 12 ns/op on the Mac.\n",
		"Benchmark deferred (load 40). 12 ns/op, measured without fractal.\n",
		"Benchmark deferred (load 40). fractal tried nothing, 12 ns/op on the Mac.\n",
		// The negated routes still refuse after a colon, a dash or a hyphenated word.
		"Benchmark deferred (load 40): fractal was not tried, 12 ns/op on the Mac.\n",
		"Benchmark deferred (load 40) - not on fractal, 12 ns/op on the Mac.\n",
		"Benchmark deferred (load 40). Not re-run on fractal, 12 ns/op on the Mac.\n",
		"Benchmark deferred (load 40). Never measured on fractal: 12 ns/op on the old kernel.\n",
		// Review of #624: an aside in parentheses or dashes does not end the negation,
		// and a hedge before the route voids the figure.
		"Benchmark deferred, load 40. 12 ns/op on the Mac, not (today) run on fractal.\n",
		"Benchmark deferred, load 40. 12 ns/op on the Mac, never - this week - measured on fractal.\n",
		"Benchmark deferred, load 40. We would run it on fractal for 12 ns/op.\n",
		"Benchmark deferred, load 40. I expect fractal gives 12 ns/op.\n",
		"Benchmark deferred, load 40. If fractal answers it gives 12 ns/op.\n",
		// "adds the missing measurement" is no answer when conditioned, put off, or
		// without a figure.
		"Benchmark deferred, load 40. Once the host is quiet, this PR adds the missing measurement.\n",
		"Benchmark deferred, load 40, so this PR adds the missing benchmark in a later commit.\n",
		"Benchmark deferred, load 40. A follow-up: it adds the missing benchmark.\n",
		"Benchmark deferred under load 40; this change adds the missing benchmark.\n",
		"Benchmark deferred, load 40.\nThis PR adds the missing benchmark.\n",
		"Benchmark deferred, load 40.\nOnce quiet, this PR adds the missing benchmark: 12 ns/op.\n",
		// The figure must come after the phrase: one before it is the old figure the
		// deferral quotes, and next/tomorrow/soon/afterwards put the addition off.
		"Benchmark deferred under load 40; main was 12 ns/op last month. This PR adds the missing benchmark next week.\n",
		"Benchmark deferred under load 40 (main: 12 ns/op). This PR adds the missing measurement tomorrow.\n",
		"Benchmark deferred under load 40, main was 3x slower before. This change adds the missing comparison soon.\n",
		"Benchmark deferred under load 40, main was 12 ns/op. This PR adds the missing benchmark.\n",
		"Benchmark deferred under load 40, main was 12 ns/op. Afterwards, it adds the missing benchmark.\n",
		// "Adds the missing benchmark" is not an answer: an old figure after it,
		// "when", "eventually" and a hedge in the previous sentence all defer.
		"Benchmark deferred under load 40. This PR adds the missing benchmark. Main was 12 ns/op last month.\n",
		"Benchmark deferred under load 40. This PR adds the missing measurement when the host is quiet; main is 12 ns/op.\n",
		"Benchmark deferred under load 40. Eventually this PR adds the missing benchmark, 12 ns/op on main today.\n",
		"Benchmark deferred under load 40, to be redone. This PR adds the missing benchmark. Main is 12 ns/op.\n",
		// Seventh review: other negations of the route.
		"Benchmark deferred (load 40). fractal wasn't tried, 12 ns/op on the Mac.\n",
		"Benchmark deferred (load 40). None of it ran on fractal, 12 ns/op on the Mac.\n",
		// Nouns a deferral names without the word "measurement".
		"Machine load was 17, so no times are quoted.\n",
		"Its load average was 99-150, so the M4 comparison is deferred.\n",
		"A dedicated A/B could not run (host load 9-17).\n",
		"Not re-measured: hosts under load.\n",
		"Times unmeasured (machine load above 8).\n",
		"Load above 8, so times are not reported.\n",
		"No speed claim: the machine is loaded.\n",
		"refbench vs Julia: deferred (load above 8).\n",
		"Speed effect: unmeasured (host load above 8).\n",
		"The refbench run against SciPy is deferred (load 10 to 30).\n",
		"The README said it had not been re-measured, because the machine's load was too high.\n",
	}
	for _, s := range refused {
		if len(Scan(s)) == 0 {
			t.Errorf("allowed: %q", s)
		}
	}
	allowed := []string{
		// Fourth review: the deferral and its answer share a clause; ratios; real failures.
		"Benchmark skipped on the Mac because of load 40 and run on fractal instead: 12 ns/op.\n",
		"Benchmark not run on the Mac because of load 40 but measured on fractal: 12 ns/op.\n",
		"Deferred on the Mac at load 40 then measured on fractal: 12 ns/op.\n",
		"Not timed on the Mac (load 40). Measured on fractal: 1.4 times faster.\n",
		"Not timed on the Mac (load 40). Measured on fractal, ratio 0.83.\n",
		"Benchmark deferred, load 40. offload bench exited 71 (unreachable).\n",
		"Load 40 and fractal was unreachable, so the A/B is deferred.\n",
		"Benchmark deferred, load 40. offload bench exited 80 (disk).\n",
		"Not timed on the Mac (load 40), measured on fractal: 12 ns/op.\n",
		"Benchmark not run, host load 40, `offload bench` exited 72.\n",
		"Not timed on the Mac (load 40). Measured with `offload bench`: 12 ns/op.\n",
		"Not timed on the Mac (load 40).\nMeasured on\nfractal: 12 ns/op.\n",
		"Not timed on the Mac (load 40). Measured on the bare-metal fractal: 12 ns/op.\n",
		"Not timed on the Mac (load 40). Measured on an offload-ccdps VM: 12 ns/op.\n",
		// Third review: a comparison with an earlier version is the normal report.
		"Not timed on the Mac (load 40). Measured on fractal: 12 ns/op against 17 ns/op for the previous release.\n",
		"Not timed on the Mac (load 40). Benchmarked on fractal, 20% faster than the last release.\n",
		"Not timed on the Mac (load 40). Measured on fractal against the previous version: 12 ns/op.\n",
		"Not timed on the Mac (load 40). Measured on fractal: 12 ns/op, previously 17 ns/op.\n",
		"Not timed on the Mac (load 40). Measured on fractal an hour ago: 12 ns/op.\n",
		"Not timed on the Mac (load 40), measured on fractal: 1.4x faster than the previous version.\n",
		"Not timed on the Mac (load 40). Fractal, 3.2 ms per run against 4.1 ms before.\n",
		// Third review: honest wordings that were refused.
		"Not timed on the Mac (load 40). Ran it on fractal instead: 12 ns/op.\n",
		"Not timed on the Mac (load 40). On fractal: 12 ns/op.\n",
		"| fractal | load 12 | 12 ns/op | arm64 not measured |\n",
		"Benchmark deferred, load 40. `offload bench` exited 73 (busy) twice, then 72.\n",
		// Third review: negations that are real.
		"The benchmark is not deferred until the load drops below 8; it ran on fractal: 12 ns/op.\n",
		"None of the benchmarks were skipped, host load 40.\n",
		"No benchmark was postponed, load 40.\n",
		"Not timed on the Mac (load 40). Fractal gives 12 ns/op.\n",
		"Not timed on the Mac (load 40). Fractal gives 12 ns/op, not the Mac.\n",
		"Not timed on the Mac (load 40). Measured on the ubuntu-24.04-arm runner: 12 ns/op.\n",
		"Not measured on macOS: no offload host runs macOS code and the Mac was at load 40.\n",
		"Benchmarks on fractal (load1 9.3, exclusive core): 1.4x faster; cold start was not measured.\n",
		"Benchmarks on fractal (load 14, exclusive core): 12 ns/op, no timing regressions.\n",
		"Throughput at load 100 connections: 5 GB/s, TLS not measured.\n",
		"The benchmark harness skips rounds when the load is above 8.\n",
		"Adds --max-load: the benchmark is skipped when the host load is above the limit.\n",
		"No measurement was deferred.\n",
		"None of the benchmarks were skipped, load 40.\n",
		// Sixth review: the lowQual guard of loadedIn (a low bound is a quiet machine).
		"Benchmark skipped for the old kernel, load below 8.\n",
		// Sixth review: a negation that is not about the route stays allowed.
		"Not timed on the Mac (load 40), not even once. Measured on fractal: 12 ns/op.\n",
		"Benchmark was not run on the Mac (load 40) but on fractal: 12 ns/op.\n",
	}
	for _, s := range allowed {
		if got := Scan(s); len(got) != 0 {
			t.Errorf("refused: %q: %v", s, got)
		}
	}
}

// The known limits of the rule, written down so that a change of them is a
// decision: an answer needs a figure with a unit in its own sentence.
func TestAnswerLimits(t *testing.T) {
	for _, s := range []string{
		"Not timed on the Mac (load 40). Numbers below are from fractal.\n",
		"Not timed on the Mac (load 40). Measured on fractal.\n",
	} {
		if len(Scan(s)) == 0 {
			t.Errorf("the limit moved, update the PR body: %q", s)
		}
	}
	// An old result passes: its age is not read.
	if s := "Not timed on the Mac (load 40). Measured on fractal last month: 12 ns/op.\n"; len(Scan(s)) != 0 {
		t.Errorf("the limit moved, update the PR body: %q", s)
	}
}

// TestResultIn holds both sides of each guard of resultIn.
func TestResultIn(t *testing.T) {
	for s, want := range map[string]bool{
		"Fractal: 12 ns/op":                                 true, // route at offset 0
		"Measured on fractal: 12 ns/op":                     true,
		"12 ns/op":                                          false, // a figure names no route
		"Measured on fractal":                               false, // a route shows no figure
		"Fractal: 12 ns/op, pending":                        false, // deferral after the evidence
		"Deferred, then measured on fractal: 12 ns/op":      true,  // deferral before it
		"Fractal planned, 12 ns/op expected":                false,
		"":                                                  false,
		"offload bench exited 72":                           true,
		"offload bench exited 80":                           true,
		"offload bench exited 0":                            false, // success is no failure
		"offload bench exited 64":                           false, // usage is no failure of the route
		"offload bench exited 78":                           false, // undocumented
		"Suite ok on fractal, 100.0 % of statements":        false,
		"Fractal: 342.615 s, 4 GiB":                         false, // no performance unit
		"Measured on fractal: 1.4x":                         true,
		"Measured on fractal: 20% faster":                   true,
		"Measured on fractal: 5 MB/s":                       true,
		"fractal was not tried, 12 ns/op":                   false, // route negated
		"Never measured on fractal, 12 ns/op":               false,
		"fractal wasn't tried, 12 ns/op":                    false,
		"None of it ran on fractal, 12 ns/op":               false,
		"Not run (load 40): on fractal 12 ns/op":            true, // the negation ends at the parenthesis
		"Not run: on fractal 12 ns/op":                      true,
		"Not run (today) on fractal, 12 ns/op":              false, // an aside does not end the negation
		"We would run it on fractal for 12 ns/op":           false, // a hedge before the route
		"I expect fractal gives 12 ns/op":                   false,
		"If fractal answers it gives 12 ns/op":              false,
		"Skipped on the Mac, then run on fractal: 12 ns/op": true,
		"Not run - on fractal 12 ns/op":                     false, // a dash is an aside, it does not end the negation
		"12 ns/op on the Mac, not on fractal":               false,
		"fractal unreachable, not tried again":              true, // a failure is an answer
		"Not on the Mac but on fractal: 12 ns/op":           true,
	} {
		if got := resultIn(s); got != want {
			t.Errorf("resultIn(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestRefusalExamplesPass(t *testing.T) {
	_, err := Gate("Timing deferred, load 40.\n")
	if err == nil {
		t.Fatal("want a refusal")
	}
	for _, ex := range Examples {
		if !strings.Contains(err.Error(), ex) {
			t.Errorf("refusal does not print %q", ex)
		}
		for _, form := range []string{"Not timed on the Mac (load 40), %s.\n", "Not timed on the Mac (load 40). It was %s.\n", "Benchmark not run, host load 40; %s: 12 ns/op.\n"} {
			s := strings.Replace(form, "%s", ex, 1)
			if got := Scan(s); len(got) != 0 {
				t.Errorf("the refusal's own example is refused: %q: %v", s, got)
			}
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

func TestRefusalArch(t *testing.T) {
	err := Refusal("text", Scan("arm64 not measured (host load above 8).\n"))
	if err == nil || !strings.Contains(err.Error(), "ubuntu-24.04-arm") || !strings.Contains(err.Error(), "macOS") {
		t.Fatalf("arm64 refusal must name the arm runner, got %v", err)
	}
	err = Refusal("text", Scan("Benchmark deferred, host load 248.\n"))
	if err == nil || strings.Contains(err.Error(), "ubuntu-24.04-arm") || !strings.Contains(err.Error(), "reword") {
		t.Fatalf("amd64 refusal must not name the arm runner and must say how to reword, got %v", err)
	}
}

// stepsFor scans n deferral lines in ONE paragraph and returns the steps taken.
func stepsFor(n int) int {
	Scan(strings.Repeat("Timing deferred, load 248.\n", n))
	return steps
}

// The scan is linear: counted in steps, not seconds, so that load cannot move it.
func TestScanLinear(t *testing.T) {
	a, b := stepsFor(100), stepsFor(800)
	if a == 0 || b > 9*a {
		t.Fatalf("steps for 100 lines = %d, for 800 = %d: not linear", a, b)
	}
	// Paragraphs of many sentences with a route answer: still one read each.
	para := strings.Repeat("Timing deferred, load 248. ", 50) + "Benchmarks were run on fractal: 12 ns/op.\n\n"
	Scan(strings.Repeat(para, 10))
	small := steps
	Scan(strings.Repeat(para, 80))
	if steps > 9*small {
		t.Fatalf("steps %d -> %d: not linear", small, steps)
	}
}

// One paragraph of 50 judged sentences reads its answer once: without the
// per-paragraph memo the count is about 50 x 52.
func TestScanMemo(t *testing.T) {
	para := strings.Repeat("Timing deferred, load 248. ", 50) + "Benchmarks were run on fractal: 12 ns/op.\n"
	Scan(para)
	if steps > 200 {
		t.Fatalf("steps = %d for one paragraph: the answer is read more than once", steps)
	}
}

func TestAnsweredAtBounds(t *testing.T) {
	b := newBlocks([]string{"Benchmarks were run on fractal: 12 ns/op.", "", "other"})
	for _, line := range []int{-1, 0, 4, 99} {
		if b.answeredAt(line) {
			t.Fatalf("line %d is outside the text yet answered", line)
		}
	}
	if !b.answeredAt(1) {
		t.Fatal("line 1 holds the answer")
	}
	if b.answeredAt(3) {
		t.Fatal("line 3 is another paragraph")
	}
}

// TestGuardReturns pins the value each early return hands back, so a mutant that
// flips it is caught by an assertion and not by a crash.
func TestGuardReturns(t *testing.T) {
	// resultIn: no unhedged route; route but no evidence.
	for _, s := range []string{"We would run it on fractal for 12 ns/op", "If fractal answers: 12 ns/op", "Measured on fractal", "fractal"} {
		if resultIn(s) {
			t.Errorf("resultIn(%q) = true, want false", s)
		}
	}
	// answeredAt: out of range is unanswered, in range answered.
	b := newBlocks([]string{"Run on fractal: 12 ns/op."})
	for _, line := range []int{-5, 0, 2, 100} {
		if b.answeredAt(line) {
			t.Errorf("answeredAt(%d) = true, want false", line)
		}
	}
	if !b.answeredAt(1) {
		t.Error("answeredAt(1) = false, want true")
	}
}

func TestScanHostileSize(t *testing.T) {
	for _, unit := range []string{"Timing deferred, load 248.\n", "fractal fractal fractal ", "load load load ", "not not not deferred ", "Benchmark deferred, load 40. This PR adds the missing benchmark. "} {
		s := strings.Repeat(unit, MaxText/len(unit))
		Scan(s)
		// Steps, not wall time: a quadratic path makes steps ~ (len/unit)^2.
		if steps > len(s) {
			t.Fatalf("%q: %d steps for %d bytes: not linear", unit, steps, len(s))
		}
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
