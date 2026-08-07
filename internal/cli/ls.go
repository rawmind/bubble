package cli

import (
	"fmt"
	"io"
	"os"
	"sort"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var listBubbleVMs = vm.ListBubbleInstances
var listVMContainers = vm.ListBubbleContainers

var lsCmd = &cobra.Command{
	Use:     "ls",
	Aliases: []string{"list"},
	Short:   "List the bubble fleet and each VM's running stack (read-only)",
	Long: `List every bubble sandbox VM (per-project and the shared VM) with its
state and sizing, and under each running VM the bubble-managed running
containers grouped by compose stack plus the shell session container.

ls never creates, starts, builds, or destroys anything. It exits 0
regardless of sandbox state; a non-zero exit means the fleet enumeration
itself failed (for example, limactl is unavailable).`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkPreflight(); err != nil {
			return err
		}

		currentVM := currentFleetVM()

		fleet, err := listBubbleVMs()
		if err != nil {
			return err
		}

		out := cmd.OutOrStdout()
		if len(fleet) == 0 {
			fmt.Fprintln(out, "No bubbles found.")
			return nil
		}

		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, f := range fleet {
			marker := "  "
			if f.Name == currentVM {
				marker = "* "
			}
			sizing := fmt.Sprintf("%s CPU / %s", orUnknown(f.CPUs), orUnknown(f.Memory))
			// Every value below is a tabwriter cell, so sanitizeInline rather than
			// sanitizeField: the latter preserves \t and \n by design because it
			// also serves multi-line log bodies, and either one in a cell shifts
			// the column block or forges a whole readout row (T-19-16).
			fmt.Fprintf(w, "%s%s\t%s\t%s\t%s\n",
				marker,
				sanitizeInline(f.Name),
				sanitizeInline(f.Mode),
				sanitizeInline(f.State),
				sanitizeInline(sizing))

			if f.State != "running" {
				continue
			}

			rows, cerr := listVMContainers(f.Name)
			if cerr != nil {
				fmt.Fprintln(w, "    (container info unavailable)")
				continue
			}

			renderContainerTree(w, rows)
		}
		w.Flush()

		return nil
	},
}

func renderContainerTree(w io.Writer, rows []vm.ContainerRow) {
	byProject := map[string][]vm.ContainerRow{}
	var sessionRows []vm.ContainerRow
	for _, r := range rows {
		if r.Session != "" {
			sessionRows = append(sessionRows, r)
			continue
		}
		byProject[r.Project] = append(byProject[r.Project], r)
	}

	projects := make([]string, 0, len(byProject))
	for p := range byProject {
		projects = append(projects, p)
	}
	sort.Strings(projects)

	for _, project := range projects {
		fmt.Fprintf(w, "    %s\n", sanitizeInline(project))
		for _, r := range byProject[project] {
			label := r.Service
			if label == "" {
				label = r.Name
			}
			writeChildRow(w, label, r)
		}
	}

	if len(sessionRows) > 0 {
		fmt.Fprintln(w, "    session")
		for _, r := range sessionRows {
			writeChildRow(w, "session", r)
		}
	}
}

func writeChildRow(w io.Writer, label string, r vm.ContainerRow) {
	ports := r.Ports
	if ports == "" {
		ports = "-"
	}
	fmt.Fprintf(w, "      %s\t%s\t%s\t%s\n",
		sanitizeInline(label),
		sanitizeInline(r.Image),
		sanitizeInline(r.Status),
		sanitizeInline(ports))
}

func currentFleetVM() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	name, err := naming.NameWithPostfix(cwd)
	if err != nil {
		return ""
	}
	cfg, err := newConfig(name)
	if err != nil {
		return name
	}
	binding, hasBinding, err := config.ReadBinding(cfg)
	if err != nil {
		return name
	}
	if hasBinding && binding.Mode == config.BindingModeShared {
		return vm.SharedVMName
	}
	return name
}
