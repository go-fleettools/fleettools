package privpath

import "testing"

// Scan-only witness: runs at the head AND at the merge base, so a gap can be
// told apart as new or pre-existing. It never fails; it logs counts.
func TestR5CScanCounts(t *testing.T) {
	for _, in := range []string{
		"/Users/alicia/x\nCI: /home/runner/work/xalicia-notes/a.md\n",
		"map \\\\fileserver\\alicia$ as Z:\n",
		"open \\\\nas-alicia.local@SSL\\DavWWWRoot\\thesis\\main.tex\n",
		"see \\\\Mac\\Home\\Documents\\thesis.tex\nOn macOS the machine is fast.\n",
		"/Users/a\u200blicia/x.tex\n",
		"~\u200blicia/x.tex\n",
		"\\\\.\\UNC\\fileserver\\alicia\\thesis\\main.tex\n",
		"\\\\\\fileserver\\alicia$\\thesis\\main.tex\n",
		"/mnt/c/users/alicia/Documents/x.tex\n",
		"/Users/\x00alicia/x.tex\n",
	} {
		f := Scan(in)
		t.Logf("%d findings for %q", len(f), in)
	}
}
