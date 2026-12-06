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
func hibernateCancelHandler(cmd *cobra.Command, args []string) error {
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
			return fmt.Errorf("no pending hibernation with ID %q (see `ollama hibernate-cancel` for the list)", args[0])
		}
		fmt.Println("No pending hibernations.")
		return nil
	}

	if len(args) == 0 {
		fmt.Println("Pending hibernations (cancel with `ollama hibernate-cancel <ID|all>`):")
		for _, p := range all {
			fmt.Printf("  %s  (%s)\n", p.id, p.path)
		}
		return nil
	}

	target := args[0]
	if target == "all" {
		for _, p := range all {
			if err := os.Remove(p.path); err == nil {
				fmt.Printf("Cancelled hibernation %s\n", p.id)
			} else {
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
		if err := os.Remove(p.path); err != nil {
			return fmt.Errorf("unable to cancel %s: %w", target, err)
		}
		fmt.Printf("Cancelled hibernation %s (watcher will skip the launch)\n", target)
	}
	if !found {
		return fmt.Errorf("no pending hibernation with ID %q (see `ollama hibernate-cancel` for the list)", target)
	}
	return nil
}

var _ = time.Now
