// Command qd-host is the v2 Native Messaging host. The browser starts it when
// the extension calls connectNative and it talks over stdin/stdout only: there
// is no listening socket and nothing keeps running once it has exited.
//
// Lifecycle, as measured by the spike (docs/PROGRESS.md, "Phase 1 spike"):
//
//   - The browser starts the host through cmd.exe, outside any job object,
//     and never kills it. When the port closes - the extension disconnects,
//     its worker stops, or the browser exits or crashes - the host only sees
//     EOF on stdin. Exiting is therefore entirely the host's job.
//   - A child the host started survives the host unless something ties them
//     together, so the host puts itself in a kill-on-close job object first.
//
// So: on EOF the host stops every job as "interrupted" (partial data kept),
// lets the journal record that, and exits. On next start the extension sees
// those jobs in the hello reply and can resume them with fresh cookies.
// While connected, the host also exits by itself after idleExit with no job
// and no message, so an idle browser does not keep a process around.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/quick-download/backend/internal/config"
	"github.com/quick-download/backend/internal/cookiefile"
	"github.com/quick-download/backend/internal/downloader"
	"github.com/quick-download/backend/internal/journal"
	"github.com/quick-download/backend/internal/jsruntime"
	"github.com/quick-download/backend/internal/logsafe"
	"github.com/quick-download/backend/internal/nativemsg"
	"github.com/quick-download/backend/internal/procjob"
	"github.com/quick-download/backend/internal/saveroots"
	"github.com/quick-download/backend/internal/updater"
)

// expectedOrigin is set at build time (-ldflags "-X main.expectedOrigin=...")
// to the extension's own origin. The browser already enforces allowed_origins
// in the host manifest; this is a second check in case the manifest is edited.
var expectedOrigin = ""

// version is the qd-host build, set by register-v2.ps1 and the release build
// (-X main.version=...). It is separate from config.Version, which the v1
// daemon also reports, so the UI can tell the two engines apart.
var version = "2.0.0-dev"

const (
	idleExit      = 10 * time.Minute
	settleTimeout = 10 * time.Second
	// lockWait must exceed settleTimeout: a restarted browser can start a new
	// host while the previous one is still recording its jobs.
	lockWait = 15 * time.Second
)

func main() {
	selfTestFlag := flag.Bool("self-test", false, "print the host and version as JSON and exit (used by the updater)")
	rollbackFlag := flag.Bool("rollback", false, "restore the previous host and extension after an update")
	cleanupFlag := flag.Bool("uninstall-cleanup", false, "used by the uninstaller: stop this installation's programs and delete unfinished jobs' partial files")
	flag.Parse() // Chrome passes the caller origin and --parent-window=N
	switch {
	case *cleanupFlag:
		os.Exit(uninstallCleanup())
	case *selfTestFlag:
		os.Exit(selfTest())
	case *rollbackFlag:
		os.Exit(rollback())
	}
	os.Exit(run(os.Stdin, os.Stdout, flag.Args()))
}

func run(stdin io.Reader, stdout io.Writer, args []string) int {
	out := nativemsg.NewWriter(stdout)

	base := stateDir()
	if err := os.MkdirAll(base, 0o700); err != nil {
		fatal(out, "cannot create state folder: "+err.Error())
		return 1
	}
	cfgLog := filepath.Join(base, "logs")
	_ = os.MkdirAll(cfgLog, 0o700)
	// Redacted (no query strings, tokens or cookies) and rotated at 1 MiB.
	if f, err := logsafe.Open(filepath.Join(cfgLog, "host.log"), logsafe.MaxSize); err == nil {
		log.SetOutput(f)
		defer f.Close()
	} else {
		log.SetOutput(io.Discard) // stdout is the protocol; never log there
	}
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	origin := ""
	if len(args) > 0 {
		origin = args[0]
	}
	log.Printf("start pid=%d origin=%q version=%s", os.Getpid(), origin, version)
	if expectedOrigin != "" && origin != expectedOrigin {
		log.Printf("refusing caller %q", origin)
		fatal(out, "this host only serves the Quick Download extension")
		return 1
	}

	if err := procjob.KillChildrenWithMe(); err != nil {
		// Not fatal: downloads still work, children are killed explicitly.
		log.Printf("job object: %v", err)
	}

	lock, err := acquireLock(filepath.Join(base, "host.lock"), lockWait)
	if err != nil {
		log.Printf("lock: %v", err)
		fatal(out, err.Error())
		return 1
	}
	defer lock.Close()
	// Logs from before 2.2.0 (or an older host after a rollback) may hold
	// signed URLs: redact them in place, now that no other host writes.
	for _, f := range []string{"host.log", "host.log.1"} {
		if err := logsafe.ScrubFile(filepath.Join(cfgLog, f)); err != nil {
			log.Printf("cannot redact old log %s: %v", f, err)
		}
	}

	roots, err := saveroots.Load(filepath.Join(base, "roots.json"), defaultRoot())
	if err != nil {
		fatal(out, "cannot read approved folders: "+err.Error())
		return 1
	}
	cfg := config.ForHost(base, roots.Default())
	if n := cookiefile.Sweep(cfg.PrivateDir); n > 0 {
		log.Printf("removed %d cookie file(s) left by a crashed session", n)
	}
	jr, err := journal.Open(filepath.Join(base, "jobs.jsonl"))
	if err != nil {
		fatal(out, "cannot open job journal: "+err.Error())
		return 1
	}
	defer jr.Close()

	sess := &session{cfg: cfg, journal: jr, roots: roots, out: out, lastActivity: time.Now()}
	mgr := downloader.NewManager(cfg, sess)
	mgr.SetJournal(jr)
	// The previous session's jobs: finished ones stay in the list, unfinished
	// ones wait as "interrupted" until the user resumes or deletes them.
	mgr.Adopt(jr.All(), maxHistory)
	sess.mgr = mgr

	// YouTube needs a JavaScript runtime; fetched (pinned, verified) on first use.
	if os.Getenv("QD_NO_JS_RUNTIME") == "" {
		js := jsruntime.New(cfg.ToolsDir)
		js.Logf = log.Printf
		mgr.SetJSRuntime(js.Ensure)
	}

	if exe, err := os.Executable(); err == nil && os.Getenv("QD_NO_UPDATES") == "" {
		sess.upd = updater.New(base, version, exe)
		sess.upd.Logf = log.Printf
		mgr.SetYtDlpRefresher(func(ctx context.Context, idle func() bool) bool {
			return sess.auto() && sess.upd.RefreshYtDlp(ctx, idle)
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mgr.Run(ctx)

	idleAfter := idleExit
	if d, err := time.ParseDuration(os.Getenv("QD_IDLE_EXIT")); err == nil && d > 0 {
		idleAfter = d // measurements and tests
	}
	reason := serve(stdin, sess, idleAfter)
	log.Printf("stopping: %s", reason)
	// Staged updates go in only when nothing was downloading.
	idle := !mgr.Busy()
	mgr.Shutdown()
	if !mgr.Settled(settleTimeout) {
		log.Printf("jobs did not settle within %s", settleTimeout)
	}
	cancel()
	if idle && sess.upd != nil {
		sess.applyUpdates(false)
	}
	log.Printf("exit")
	return 0
}

// serve answers messages until the port closes or the host has been idle.
func serve(stdin io.Reader, sess *session, idle time.Duration) string {
	in := nativemsg.NewReader(stdin)
	msgs := make(chan []byte)
	done := make(chan error, 1)
	go func() {
		for {
			raw, err := in.ReadRaw()
			if err != nil {
				done <- err
				return
			}
			msgs <- raw
		}
	}()

	tick := time.NewTicker(idle / 20)
	defer tick.Stop()
	for {
		select {
		case raw := <-msgs:
			if err := sess.out.Write(sess.handle(raw)); err != nil {
				log.Printf("reply: %v", err)
			}
		case err := <-done:
			if errors.Is(err, io.EOF) {
				return "port closed"
			}
			return "read error: " + err.Error()
		case <-tick.C:
			if sess.mgr.Busy() {
				sess.touch()
			} else if sess.idleFor() >= idle {
				// Install staged updates while the port is still open, so the
				// extension can reload into its new files.
				if sess.upd != nil {
					sess.applyUpdates(true)
				}
				_ = sess.out.Write(event{V: protocolVersion, Type: "event", Event: "bye",
					Data: map[string]string{"reason": "idle"}})
				return fmt.Sprintf("idle for %s", idle)
			}
		}
	}
}

func fatal(out *nativemsg.Writer, msg string) {
	_ = out.Write(event{V: protocolVersion, Type: "event", Event: "fatal", Data: map[string]string{"error": msg}})
}
