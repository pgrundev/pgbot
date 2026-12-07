//go:build darwin

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
)

// cleanupMonitor unloads and deletes the LaunchAgent. With all, it also deletes
// the Keychain item (by service/account name only — no secret is ever passed),
// the settings, state, lock and log files, and the PgBot.app notifier.
func cleanupMonitor(l monitorLeftovers, out io.Writer, all bool) error {
	if !all {
		// Delete the plist first: booting out our own job ends this process.
		_ = os.Remove(l.plist)
		_ = exec.Command("/bin/launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+l.label).Run()
		return nil
	}
	found := exec.Command("/bin/launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+l.label).Run() == nil
	if err := os.Remove(l.plist); err == nil {
		found = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Exit status 44 = item not found.
	if exec.Command("/usr/bin/security", "delete-generic-password", "-s", l.label, "-a", "connection").Run() == nil {
		found = true
		fmt.Fprintln(out, "✓ Saved connection removed from the Keychain")
	}
	for _, f := range l.files {
		if err := os.Remove(f); err == nil {
			found = true
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(out, "! "+err.Error())
		}
	}
	if _, err := os.Stat(l.notifier); err == nil {
		found = true
		_ = exec.Command("/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister", "-u", l.notifier).Run()
		if err := os.RemoveAll(l.notifier); err != nil {
			fmt.Fprintln(out, "! "+err.Error())
		}
	}
	for _, d := range l.dirs {
		_ = os.Remove(d) // only if empty
	}
	if !found {
		fmt.Fprintln(out, "Nothing to clean up — PgBot Monitor was not set up on this Mac.")
		return nil
	}
	fmt.Fprintln(out, "✓ PgBot Monitor removed (schedule, settings, log and notifier).")
	fmt.Fprintln(out, "  Baseline history used by `pgbot inspect` / `diff` was left untouched.")
	return nil
}
