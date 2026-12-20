// Command loadsample is how the load-deferral gate (internal/loaddefer) was
// MEASURED: it reads the JSON that ghget prints (an issue/PR/comment list, or a
// search result {"items": [...]}, any number of pages concatenated), runs the
// gate over every title and body, prints one line per REFUSED text so the false
// positives can be read, not counted, and ends with the totals. It reads files;
// it never calls the network.
//
//	go run ./internal/loadsample prs-a.json comments-a.json
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/go-fleettools/fleettools/internal/loaddefer"
)

// Item is the part of an issue, pull request or comment the gate reads.
type Item struct {
	URL   string `json:"html_url"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Load reads a stream of JSON values, each an array of items or {"items": [...]}.
func Load(r io.Reader) ([]Item, error) {
	dec := json.NewDecoder(r)
	var all []Item
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err == io.EOF {
			return all, nil
		} else if err != nil {
			return nil, err
		}
		var arr []Item
		if err := json.Unmarshal(raw, &arr); err != nil {
			var wrap struct {
				Items []Item `json:"items"`
			}
			if err2 := json.Unmarshal(raw, &wrap); err2 != nil {
				return nil, err
			}
			arr = wrap.Items
		}
		all = append(all, arr...)
	}
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, "usage: loadsample file.json...")
		return 64
	}
	seen := map[string]bool{}
	total, refused := 0, 0
	for _, a := range args {
		f, err := os.Open(a)
		if err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		items, err := Load(f)
		f.Close()
		if err != nil {
			fmt.Fprintf(errw, "%s: %v\n", a, err)
			return 1
		}
		for _, it := range items {
			if seen[it.URL] {
				continue
			}
			seen[it.URL] = true
			total++
			if _, err := loaddefer.Gate(it.Title + "\n\n" + it.Body); err != nil {
				refused++
				fmt.Fprintf(out, "REFUSE %s\n%v\n\n", it.URL, err)
			}
		}
	}
	fmt.Fprintf(out, "texts %d, refused %d\n", total, refused)
	return 0
}
