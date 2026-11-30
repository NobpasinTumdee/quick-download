// Command qd-nmtest talks to qd-host exactly as the browser does - framed JSON
// over the host's stdin/stdout - so the host can be tried by hand before the
// v2 extension exists.
//
//	qd-nmtest [-snapshots] path\to\qd-host.exe
//
// Type one message per line; "v" and "id" are filled in when missing:
//
//	{"type":"hello"}
//	{"type":"enqueue","request":{"url":"https://example.com/file.zip"}}
//	{"type":"roots.add","path":"D:\\Media"}
//
// Replies print as JSON. Job snapshots print as one summary line per job, or
// in full with -snapshots. Closing stdin (Ctrl+Z, Enter) closes the port the
// way a browser exit does.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"

	"github.com/quick-download/backend/internal/nativemsg"
)

// testOrigin is what Chrome would pass for the extension.
const testOrigin = "chrome-extension://qd-nmtest/"

func main() {
	full := flag.Bool("snapshots", false, "print job snapshots in full")
	origin := flag.String("origin", testOrigin, "caller origin to pass (an installed host accepts only the real extension origin)")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: qd-nmtest [-snapshots] path\\to\\qd-host.exe")
		os.Exit(2)
	}

	cmd := exec.Command(flag.Arg(0), *origin, "--parent-window=0")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	go func() {
		r := nativemsg.NewReader(stdout)
		last := map[string]string{}
		for {
			raw, err := r.ReadRaw()
			if err != nil {
				return
			}
			var m struct {
				Type  string `json:"type"`
				Event string `json:"event"`
				Data  struct {
					Jobs []struct {
						ID         string  `json:"id"`
						State      string  `json:"state"`
						Progress   float64 `json:"progress"`
						Filename   string  `json:"filename"`
						Error      string  `json:"error"`
						Downloaded int64   `json:"downloaded"`
					} `json:"jobs"`
				} `json:"data"`
			}
			_ = json.Unmarshal(raw, &m)
			if m.Type == "event" && m.Event == "snapshot" && !*full {
				for _, j := range m.Data.Jobs {
					line := fmt.Sprintf("job %s  %-11s %5.1f%%  %s", j.ID, j.State, j.Progress, j.Filename)
					if j.Error != "" {
						line += "  error: " + j.Error
					}
					// Only print when something visible changed.
					key := fmt.Sprintf("%s|%.0f|%s", j.State, j.Progress/10, j.Filename)
					if last[j.ID] != key {
						last[j.ID] = key
						fmt.Println(line)
					}
				}
				continue
			}
			fmt.Println(string(raw))
		}
	}()

	w := nativemsg.NewWriter(stdin)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	seq := 0
	for in.Scan() {
		line := in.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			fmt.Fprintln(os.Stderr, "not JSON:", err)
			continue
		}
		seq++
		if _, ok := msg["v"]; !ok {
			msg["v"] = 1
		}
		if _, ok := msg["id"]; !ok {
			msg["id"] = fmt.Sprint(seq)
		}
		if err := w.Write(msg); err != nil {
			fmt.Fprintln(os.Stderr, "send:", err)
			break
		}
	}
	stdin.Close() // the port closes; the host interrupts its jobs and exits
	err := cmd.Wait()
	fmt.Fprintln(os.Stderr, "host exited:", err)
}
