package reviewledger

import (
	"bufio"
	"encoding/json"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// trafficDir, when set (`go test -run TestTraffic -v . -args -traffic DIR`),
// makes TestTraffic judge every Bash command found in the transcripts under DIR
// and report how many the judge refuses and the top shapes of the refusals.
// It asserts nothing: it is the measurement of false refusals (a transcript
// command is, nearly always, not a merge). Without the flag it does nothing.
var trafficDir = flag.String("traffic", "", "directory of Claude Code .jsonl transcripts to judge")

type tuBlock struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Input struct {
		Command string `json:"command"`
	} `json:"input"`
}

type tuLine struct {
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// shape is the first word of the command and the head of the refusal.
func shape(cmd, why string) string {
	f := strings.Fields(cmd)
	first := "?"
	if len(f) > 0 {
		first = f[0]
	}
	if i := strings.IndexByte(why, ':'); i > 0 {
		why = why[:i]
	}
	if len(why) > 70 {
		why = why[:70]
	}
	return first + " | " + why
}

func TestTraffic(t *testing.T) {
	if *trafficDir == "" {
		t.Skip("no -traffic directory: measurement only")
	}
	total, denied := 0, 0
	shapes := map[string]int{}
	examples := map[string]string{}
	filepath.WalkDir(*trafficDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return nil
		}
		defer f.Close()
		r := bufio.NewReaderSize(f, 1<<20)
		for {
			line, rerr := r.ReadBytes('\n')
			if len(line) > 0 && strings.Contains(string(line), `"tool_use"`) {
				var l tuLine
				var blocks []tuBlock
				if json.Unmarshal(line, &l) == nil && json.Unmarshal(l.Message.Content, &blocks) == nil {
					for _, b := range blocks {
						if b.Type != "tool_use" || b.Name != "Bash" || b.Input.Command == "" {
							continue
						}
						total++
						if _, _, jerr := ReviewURLs(b.Input.Command); jerr != nil {
							denied++
							k := shape(b.Input.Command, jerr.Error())
							shapes[k]++
							if _, ok := examples[k]; !ok {
								examples[k] = clip(b.Input.Command)
							}
						}
					}
				}
			}
			if rerr == io.EOF || rerr != nil {
				break
			}
		}
		return nil
	})
	type kv struct {
		k string
		n int
	}
	var top []kv
	for k, n := range shapes {
		top = append(top, kv{k, n})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].n > top[j].n || top[i].n == top[j].n && top[i].k < top[j].k })
	t.Logf("TRAFFIC denied %d of %d Bash commands", denied, total)
	for i, e := range top {
		if i == 10 {
			break
		}
		t.Logf("TRAFFIC %5d  %s   e.g. %s", e.n, e.k, examples[e.k])
	}
}
