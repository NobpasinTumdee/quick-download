package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/quick-download/backend/internal/updater"
)

// Updates (see internal/updater):
//   - the daily check starts in the background on hello, unless the user
//     turned automatic updates off;
//   - whatever it staged is installed when the host stops with nothing
//     downloading (idle exit or the browser closing the port);
//   - the extension compares hello's installedExtension with its own
//     version and reloads itself when its files were replaced.

func (s *session) auto() bool { return s.upd != nil && !s.manualUpdates.Load() }

func (s *session) maybeCheckUpdates() {
	if !s.auto() || !s.upd.Due() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		if _, err := s.upd.Check(ctx); err != nil {
			log.Printf("update check failed: %v", err)
		}
	}()
}

// checkUpdatesNow is "Check now" in Settings: it runs in the background and
// reports through an "update" event.
func (s *session) checkUpdatesNow() map[string]any {
	if s.upd == nil {
		return map[string]any{"available": false}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		if _, err := s.upd.Check(ctx); err != nil {
			log.Printf("update check failed: %v", err)
		}
		s.emit("update", s.updateStatus())
	}()
	st := s.updateStatus()
	st["checking"] = true
	return st
}

func (s *session) updateStatus() map[string]any {
	if s.upd == nil {
		return map[string]any{"available": false}
	}
	st := s.upd.Load()
	return map[string]any{
		"available":    true,
		"auto":         s.auto(),
		"installed":    s.upd.Installed(),
		"hostVersion":  version,
		"lastCheck":    st.LastCheck,
		"lastError":    st.LastError,
		"ytdlp":        st.YtDlpInstalled,
		"ytdlpLatest":  st.YtDlpLatest,
		"ytdlpStaged":  st.YtDlpStaged,
		"hostLatest":   st.HostLatest,
		"hostStaged":   st.HostStaged,
		"hostApplied":  st.HostApplied,
		"hostPrevious": st.HostPrevious,
	}
}

func (s *session) installedExtension() string {
	if s.upd == nil {
		return ""
	}
	return s.upd.InstalledExtensionVersion()
}

func (s *session) emit(name string, data any) {
	if err := s.out.Write(event{V: protocolVersion, Type: "event", Event: name, Data: data}); err != nil {
		log.Printf("event %s: %v", name, err)
	}
}

// applyUpdates installs staged updates; only call with nothing downloading.
// When the port is still open the extension hears about it right away.
func (s *session) applyUpdates(portOpen bool) {
	if !s.auto() {
		return
	}
	applied, err := s.upd.ApplyIdle()
	if err != nil {
		log.Printf("update not applied: %v", err)
	}
	if applied.YtDlp == "" && applied.Host == "" {
		return
	}
	log.Printf("updates applied: yt-dlp=%q quick-download=%q", applied.YtDlp, applied.Host)
	if portOpen {
		s.emit("updated", applied)
	}
}

// selfTest is "qd-host --self-test": the updater runs it on a new binary
// before and after installing it.
func selfTest() int {
	b, _ := json.Marshal(map[string]string{"host": "qd-host", "version": version})
	fmt.Println(string(b))
	return 0
}

// rollback is "qd-host --rollback": back to the previous host and extension.
func rollback() int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	u := updater.New(stateDir(), version, exe)
	if err := u.Rollback(); err != nil {
		fmt.Fprintln(os.Stderr, "rollback:", err)
		return 1
	}
	fmt.Println("rolled back; restart the browser")
	return 0
}
