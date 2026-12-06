package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	agenttools "github.com/ollama/ollama/agent/tools"
)

// hibernateCancelHandler implements `ollama hibernate-cancel [ID|all]`:
// cancels pending hibernations by deleting their sleep snapshots. The detached
// watcher checks for the snapshot before launching and skips a cancelled
// sleep, so deleting the file is the whole cancel operation. With no argument
// it lists pending sleeps; "all" cancels every pending sleep.
//
// Before deleting a snapshot the handler prints its wake note: the note lives
// only in that file, so cancelling destroys the record of where the work
// stopped. --keep-note renames the snapshot to <id>.cancelled.json instead of
// deleting it (the watcher's `-f $SNAP` check still trips, and the 7-day TTL
// sweep collects the renamed file later).
func HibernateCancelHandler(args []string, keepNote bool) error {
	dir := agenttools.HibernateDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("No pending hibernations.")
			return nil
		}
		return err
	}

	type pending struct {
		id   string
		path string
	}
	var all []pending
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if !agenttools.ValidHibernateID(id) {
			continue
		}
		all = append(all, pending{id: id, path: filepath.Join(dir, e.Name())})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id < all[j].id })

	if len(all) == 0 {
		// With an explicit target, a missing snapshot is an error (the user may
		// have typed the id wrong); with no args it is just an empty list.
		if len(args) > 0 {
			return fmt.Errorf("no pending hibernation with ID %q (see `hibernate-cancel` with no arguments for the list)", args[0])
		}
		fmt.Println("No pending hibernations.")
		return nil
	}

	if len(args) == 0 {
		fmt.Println("Pending hibernations (cancel with `[ollama|lama] hibernate-cancel <ID|all> [--keep-note]`):")
		for _, p := range all {
			fmt.Printf("  %s  (%s)\n", p.id, p.path)
		}
		return nil
	}

	// cancelOne applies the cancel policy (print note, delete or keep) to one
	// pending sleep.
	cancelOne := func(p pending) error {
		if snap, err := agenttools.HibernateSnapshotFromFile(p.id); err == nil {
			fmt.Printf("Wake note of %s (model %s, wake %s):\n", p.id, snap.Model, wakeLabel(snap.WakeAt))
			for _, line := range strings.Split(strings.TrimSpace(snap.Message), "\n") {
				fmt.Printf("  %s\n", line)
			}
			fmt.Println()
		}
		if keepNote {
			keep := strings.TrimSuffix(p.path, ".json") + ".cancelled.json"
			if err := os.Rename(p.path, keep); err != nil {
				return err
			}
			fmt.Printf("Cancelled hibernation %s (note kept: %s)\n", p.id, keep)
			return nil
		}
		if err := os.Remove(p.path); err != nil {
			return err
		}
		fmt.Printf("Cancelled hibernation %s (watcher will skip the launch)\n", p.id)
		return nil
	}

	target := args[0]
	if target == "all" {
		for _, p := range all {
			if err := cancelOne(p); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: unable to cancel %s: %v\n", p.id, err)
			}
		}
		return nil
	}

	found := false
	for _, p := range all {
		if p.id != target {
			continue
		}
		found = true
		if err := cancelOne(p); err != nil {
			return fmt.Errorf("unable to cancel %s: %w", target, err)
		}
	}
	if !found {
		return fmt.Errorf("no pending hibernation with ID %q (see `hibernate-cancel` with no arguments for the list)", target)
	}
	return nil
}

// wakeLabel renders the scheduled wake time, or "ASAP"/"manual" for the
// zero/negative cases, matching the tool's own wording.
func wakeLabel(wakeAt time.Time) string {
	if wakeAt.IsZero() {
		return "manual (no auto-wake)"
	}
	return wakeAt.Format(agenttools.HibernateTimeFormat)
}

// runHibernateCancel is the cobra wrapper: `hibernate-cancel [ID|all] [--keep-note]`.
func runHibernateCancel(cmd *cobra.Command, args []string) error {
	keep, err := cmd.Flags().GetBool("keep-note")
	if err != nil {
		keep = false
	}
	return HibernateCancelHandler(args, keep)
}

var _ = time.Now
