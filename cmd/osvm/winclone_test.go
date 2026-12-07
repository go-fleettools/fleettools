package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
	"time"
)

func TestCloneUnattendXML(t *testing.T) {
	for _, vm := range []bool{true, false} {
		doc := cloneUnattendXML(vm)
		dec := xml.NewDecoder(strings.NewReader(doc))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("vmMode=%t: not well-formed: %v", vm, err)
			}
		}
		if got := strings.Contains(doc, "<VMModeOptimizations>"); got != vm {
			t.Errorf("vmMode=%t: VMModeOptimizations present = %t", vm, got)
		}
		for _, bad := range []string{"<Password>", "<LocalAccount", "<AutoLogon>", "<PlainText>"} {
			if strings.Contains(doc, bad) {
				t.Errorf("the clone answer file must carry no account or password: found %s", bad)
			}
		}
		for _, want := range []string{"<HideOnlineAccountScreens>true", "<HideWirelessSetupInOOBE>true", "<SkipMachineOOBE>true", "<SkipUserOOBE>true", "<WillReboot>OnRequest"} {
			if !strings.Contains(doc, want) {
				t.Errorf("vmMode=%t: clone answer file lacks %q", vm, want)
			}
		}
		// the specialize commands run in this order: begin marker, cloudbase, end marker
		last := -1
		for _, m := range []string{cloneMarkSpecializeBegin, "Cloudbase-Init", cloneMarkSpecializeEnd} {
			i := strings.Index(doc, m)
			if i < 0 || i < last {
				t.Fatalf("vmMode=%t: %q is missing or out of order in the specialize pass", vm, m)
			}
			last = i
		}
	}
}

func TestBuildMediaCarriesTheCloneAnswerFile(t *testing.T) {
	files := buildMediaFiles("Windows 11 Pro", "pw")
	got, ok := files[cloneUnattendName]
	if !ok {
		t.Fatalf("the media lacks %s", cloneUnattendName)
	}
	if string(got) != cloneUnattendXML(true) {
		t.Error("the media's clone answer file is not cloneUnattendXML(true)")
	}
	for _, n := range []string{"autounattend.xml", provisionName, firstLogonName} {
		if len(files[n]) == 0 {
			t.Errorf("the media lacks %s", n)
		}
	}
}

func TestSysprepUsesTheCloneAnswerFile(t *testing.T) {
	for _, want := range []string{
		`C:\osvm-clone-unattend.xml`,
		`-Name UnattendFile`,
		`HKLM:\System\Setup`,
		"echo OSVM: " + cloneMarkSetupComplete,
	} {
		if !strings.Contains(provisionScript, want) {
			t.Errorf("winprovision.ps1 lacks %q", want)
		}
	}
	if !strings.Contains(firstLogonScript, "osvm-clone-unattend.xml") {
		t.Error("winfirstlogon.ps1 does not copy the clone answer file")
	}
}

func TestMarkerSeqNeedsTheOrder(t *testing.T) {
	m := &markerSeq{want: cloneGateMarkers}
	// the last marker alone, and a second occurrence of one already seen, do not advance
	for _, l := range []string{"OSVM: " + cloneMarkRunnerReady, "noise", "OSVM: " + cloneMarkSpecializeEnd} {
		if m.feed(l) {
			t.Fatalf("done after %q", l)
		}
	}
	if m.missing() != cloneMarkSpecializeBegin {
		t.Fatalf("missing = %q, want %q", m.missing(), cloneMarkSpecializeBegin)
	}
	done := false
	for _, mk := range cloneGateMarkers {
		done = m.feed("  OSVM: " + mk + " \r")
	}
	if !done || m.missing() != "" {
		t.Errorf("all four in order: done=%t missing=%q", done, m.missing())
	}
}

func TestCloneUserDataStartsWithTheHeaderLine(t *testing.T) {
	for name, ud := range map[string][]byte{"gate": cloneUserData(), "report": reportUserData()} {
		if !bytes.HasPrefix(ud, []byte("#ps1_sysnative\n")) {
			t.Errorf("%s userdata must start with the #ps1_sysnative header and a newline: %q", name, ud[:20])
		}
	}
	if !strings.Contains(string(cloneUserData()), "OSVM: "+cloneMarkRunnerReady) {
		t.Error("the gate's userdata does not print the runner-ready marker")
	}
}

func TestReportUserDataReadsNoSecrets(t *testing.T) {
	ud := string(reportUserData())
	for _, bad := range []string{"cloudbase-init.conf", "cloudbase-init-unattend.conf", `\conf`, "user_data", "userdata", "Get-Content $conf", "metadata", "password"} {
		if strings.Contains(strings.ToLower(ud), strings.ToLower(bad)) {
			t.Errorf("the report userdata mentions %q", bad)
		}
	}
	for _, want := range []string{"OSVM-REPORT-END", "Stop-Computer -Force", "TotalCount 60", "-Tail 60"} {
		if !strings.Contains(ud, want) {
			t.Errorf("the report userdata lacks %q", want)
		}
	}
}

func TestReportParser(t *testing.T) {
	p := newReportParser()
	for _, l := range []string{
		"junk", "OSVM-REPORT panther_first=2026-12-07 10:00:00", "  OSVM-REPORT uptime_s=12\r",
		"OSVM-REPORT uptime_s=13", "OSVM-REPORT-END",
	} {
		done, err := p.feed(l)
		if err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		if done != (l == "OSVM-REPORT-END") {
			t.Fatalf("%q: done=%t", l, done)
		}
	}
	got := strings.Join(p.lines(), "|")
	if got != "panther_first=2026-12-07 10:00:00|uptime_s=13" {
		t.Errorf("report = %q (sorted, the last value of a repeated key wins)", got)
	}
}

func TestReportParserRefusals(t *testing.T) {
	long := "OSVM-REPORT k=" + strings.Repeat("a", reportMaxValue+1)
	for name, l := range map[string]string{
		"no equals":      "OSVM-REPORT novalue",
		"upper key":      "OSVM-REPORT Key=1",
		"empty key":      "OSVM-REPORT =1",
		"long key":       "OSVM-REPORT " + strings.Repeat("k", 41) + "=1",
		"long value":     long,
		"escape in val":  "OSVM-REPORT k=a\x1b[2J",
		"redirect":       "OSVM-REPORT k=a>b",
		"dollar":         "OSVM-REPORT k=$(x)",
		"non-ascii":      "OSVM-REPORT k=é",
		"key with space": "OSVM-REPORT a b=1",
	} {
		if _, err := newReportParser().feed(l); err == nil {
			t.Errorf("%s: %q was accepted", name, l)
		}
	}
	p := newReportParser()
	for i := 0; i < reportMaxKeys; i++ {
		if _, err := p.feed("OSVM-REPORT k" + strings.Repeat("x", i%5) + string(rune('a'+i/5)) + "=1"); err != nil {
			t.Fatalf("key %d refused: %v", i, err)
		}
	}
	if _, err := p.feed("OSVM-REPORT onetoomany=1"); err == nil {
		t.Error("a 41st key was accepted")
	}
	// a repeated key is not a new key
	if _, err := p.feed("OSVM-REPORT ka=2"); err != nil {
		t.Errorf("a repeat of key ka was refused at the cap: %v", err)
	}
}

// cloneFake makes the fake a cloud whose server s1 is already powered off with
// the given console, volume polls and console follows instantaneous.
func cloneFake(t *testing.T, console string) *fakeCloud {
	t.Helper()
	pv, pf := volPoll, cloneFollowEvery
	volPoll, cloneFollowEvery = time.Millisecond, time.Millisecond
	t.Cleanup(func() { volPoll, cloneFollowEvery = pv, pf })
	f := newFake(t)
	f.srvStatus = "SHUTOFF"
	f.console = console
	return f
}

const goodClone = "OSVM: clone-specialize-begin\nOSVM: clone-specialize-end\nOSVM: clone-setupcomplete\nOSVM: clone-runner-ready\n"

func cloneBuildArgs(extra ...string) []string {
	return append([]string{cloudArg, "image-build-windows", "--iso=unused.iso", "--name=win", "--network=private-network", "--security-group=default", "--resume-builder=s1"}, extra...)
}

func TestCloneGatePassRenamesTheCandidate(t *testing.T) {
	f := cloneFake(t, "OSVM: "+buildMarker+"\n"+goodClone)
	out, err := run(cloneBuildArgs("--clone-timeout=5s")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"candidate active", "clone-runner-ready", "image active: win id=img1", "builder deleted: s1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	all := strings.Join(f.created, "\n")
	for _, want := range []string{`"name":"win-candidate"`, "PATCH /image/v2/images/img1", `"value":"win"`, "POST /volume/v3/p1/volumes", "DELETE /compute/v2.1/servers/s1"} {
		if !strings.Contains(all, want) {
			t.Errorf("requests lack %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "DELETE /image/v2/images/img1") {
		t.Error("a passing candidate was deleted")
	}
	// the clone is created from the candidate with the gate's userdata
	if !strings.Contains(all, `"user_data"`) {
		t.Errorf("the clone was created without userdata:\n%s", all)
	}
}

func TestCloneGateFailKeepsTheNameAndCleansUp(t *testing.T) {
	// the clone never reaches setupcomplete: the gate must name that marker
	f := cloneFake(t, "OSVM: "+buildMarker+"\nOSVM: clone-specialize-begin\nOSVM: clone-specialize-end\n")
	out, err := run(cloneBuildArgs("--clone-timeout=5s")...)
	if err == nil || !strings.Contains(err.Error(), "OSVM: "+cloneMarkSetupComplete) {
		t.Fatalf("err = %v, want a refusal naming %s\n%s", err, cloneMarkSetupComplete, out)
	}
	all := strings.Join(f.created, "\n")
	if strings.Contains(all, "PATCH /image/v2/images/img1") {
		t.Error("a failed candidate was given the final name")
	}
	for _, want := range []string{"DELETE /image/v2/images/img1", "DELETE /compute/v2.1/servers/s1"} {
		if !strings.Contains(all, want) {
			t.Errorf("failed gate did not clean up: lacks %q:\n%s", want, all)
		}
	}
	if strings.Contains(out, "builder deleted") {
		t.Errorf("the builder is deleted by the caller after a pass only:\n%s", out)
	}
}

func TestCloneGateKeepBuilderKeepsTheCandidate(t *testing.T) {
	f := cloneFake(t, "OSVM: "+buildMarker+"\n")
	_, err := run(cloneBuildArgs("--clone-timeout=5s", "--keep-builder")...)
	if err == nil {
		t.Fatal("a clone with no marker passed the gate")
	}
	if strings.Contains(strings.Join(f.created, "\n"), "DELETE /image/v2/images/img1") {
		t.Error("--keep-builder must keep the candidate image")
	}
}

func TestCloneGateTimeout(t *testing.T) {
	f := newFake(t)
	pv, pf := volPoll, cloneFollowEvery
	volPoll, cloneFollowEvery = time.Millisecond, time.Millisecond
	t.Cleanup(func() { volPoll, cloneFollowEvery = pv, pf })
	f.console = "OSVM: clone-specialize-begin\n"
	c, err := connect(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	env, err := resolveCloneEnv(t.Context(), c, "private-network", "default", "")
	if err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	err = cloneGate(t.Context(), c, env, "img1", "win", 50*time.Millisecond, &w)
	if err == nil || !strings.Contains(err.Error(), "OSVM: "+cloneMarkSpecializeEnd) {
		t.Fatalf("err = %v, want the missing marker named", err)
	}
	if !strings.Contains(strings.Join(f.created, "\n"), "DELETE /compute/v2.1/servers/s1") {
		t.Error("the clone was not deleted after a timeout")
	}
}

func TestResumePathAlsoResolvesTheEnvironment(t *testing.T) {
	f := cloneFake(t, "OSVM: "+buildMarker+"\n"+goodClone)
	f.nets = `{"networks":[]}` // the fake ignores the name filter, so an empty list stands for an unknown network
	_, err := run(cloudArg, "image-build-windows", "--iso=unused.iso", "--name=win", "--network=nope", "--security-group=default", "--resume-builder=s1")
	if err == nil || !strings.Contains(err.Error(), `network "nope"`) {
		t.Errorf("err = %v: the resume path must resolve the network before the gate", err)
	}
}

func TestWindowsBootReportEndToEnd(t *testing.T) {
	f := cloneFake(t, goodClone+
		"OSVM-REPORT panther_first=2026-12-07 10:00:00\nOSVM-REPORT uptime_s=321\nOSVM-REPORT-END\n")
	out, err := run(cloudArg, "windows-boot-report", "--image=img1", "--network=private-network", "--security-group=default", "--timeout=5s")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"volume available", "server created", "status SHUTOFF", "marker clone-runner-ready", "report end", "report:", "  panther_first=2026-12-07 10:00:00", "  uptime_s=321"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(strings.Join(f.created, "\n"), "DELETE /compute/v2.1/servers/s1") {
		t.Error("the report clone was not deleted")
	}
}

func TestWindowsBootReportRefusals(t *testing.T) {
	cloneFake(t, "no end marker\n")
	if _, err := run(cloudArg, "windows-boot-report", "--image=img1", "--network=private-network", "--security-group=default", "--timeout=5s"); err == nil || !strings.Contains(err.Error(), reportEndMark) {
		t.Errorf("a clone that powers off without the end marker: err = %v", err)
	}
	cloneFake(t, "OSVM-REPORT Bad Key=1\n")
	if _, err := run(cloudArg, "windows-boot-report", "--image=img1", "--network=private-network", "--security-group=default", "--timeout=5s"); err == nil || !strings.Contains(err.Error(), "report key") {
		t.Errorf("a bad key: err = %v", err)
	}
	for name, args := range map[string][]string{
		"no cloud":    {"windows-boot-report", "--image=i", "--network=n", "--security-group=g"},
		"no image":    {cloudArg, "windows-boot-report", "--network=n", "--security-group=g"},
		"no group":    {cloudArg, "windows-boot-report", "--image=i", "--network=n"},
		"bad timeout": {cloudArg, "windows-boot-report", "--image=i", "--network=n", "--security-group=g", "--timeout=0s"},
	} {
		if _, err := run(args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
