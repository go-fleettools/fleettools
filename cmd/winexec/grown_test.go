package main

import (
	"os"
	"testing"
)

// A file that grew (or shrank) between the plan and the copy is refused and
// nothing past its planned size is sent.
func TestFileChangedAfterPlanIsRefused(t *testing.T) {
	for name, content := range map[string]string{
		"grown":  "MZ-fake-test-binary" + string(make([]byte, 4096)),
		"shrunk": "MZ",
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, behaviour{})

			saved := openFile

			defer func() { openFile = saved }()

			openFile = func(p string) (*os.File, error) {
				if p == e.bin {
					if err := os.WriteFile(p, []byte(content), 0o700); err != nil {
						t.Fatal(err)
					}
				}

				return os.Open(p)
			}

			code, err, _, _ := runEnv(t, e)
			wantFail(t, code, err, ExDataErr, "changed size")

			if b, ok := e.host.file("pkg/test.exe"); ok {
				t.Fatalf("%d bytes were sent", len(b))
			}

			if e.host.present() != 0 {
				t.Fatal("directory left")
			}
		})
	}
}
