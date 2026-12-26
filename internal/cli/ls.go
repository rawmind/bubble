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
	"bubble/internal/workspace"
)

var listBubbleVMs = vm.ListBubbleInstances
var listVMContainers = vm.ListBubbleContainers

var lsCmd = &cobra.Command{
	Use:     "ls",
	Aliases: []string{"list"},
	Short:   "List the bubble fleet and each VM's running stack (read-only)",
	Long: `List every bubble sandbox VM (per-project and the shared VM) with its
state, sizing and named workspace, and under each running VM the bubble-managed running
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

		workspaces := workspace.NamesBySandbox()
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, f := range fleet {
			marker := "  "
			if f.Name == currentVM {
				marker = "* "
			}
			sizing := fmt.Sprintf("%s CPU / %s", orUnknown(f.CPUs), orUnknown(f.Memory))
			named := workspacesOnVM(f.Name, workspaces)
			if named != "" {
				named = "\tworkspace: " + named
			}
			fmt.Fprintf(w, "%s%s\t%s\t%s\t%s%s\n",
				marker,
				sanitizeInline(f.Name),
				sanitizeInline(f.Mode),
				sanitizeInline(f.State),
				sanitizeInline(sizing),
				named)

			if f.State != "running" {
				continue
			}

			rows, cerr := listVMContainers(f.Name)
			if cerr != nil {
				fmt.Fprintln(w, "    (container info unavailable)")
				continue
			}

			if f.Name == vm.SharedVMName {
				renderContainerTree(w, rows, workspaces)
			} else {
				renderContainerTree(w, rows, nil)
			}
		}
		w.Flush()

		return nil
	},
}

func renderContainerTree(w io.Writer, rows []vm.ContainerRow, workspaces map[string]string) {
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
		heading := sanitizeInline(project)
		if named := workspaces[project]; named != "" {
			heading += " (workspace: " + named + ")"
		}
		fmt.Fprintf(w, "    %s\n", heading)
		for _, r := range byProject[project] {
			label := r.Service
			if label == "" {
				label = r.Name
			}
			writeChildRow(w, label, "", r)
		}
	}

	if len(sessionRows) > 0 {
		fmt.Fprintln(w, "    session")
		for _, r := range sessionRows {
			writeChildRow(w, "session", workspaces[r.Session], r)
		}
	}
}

func writeChildRow(w io.Writer, label, named string, r vm.ContainerRow) {
	if named != "" {
		named = "\tworkspace: " + named
	}
	ports := r.Ports
	if ports == "" {
		ports = "-"
	}
	fmt.Fprintf(w, "      %s\t%s\t%s\t%s%s\n",
		sanitizeInline(label),
		sanitizeInline(r.Image),
		sanitizeInline(r.Status),
		sanitizeInline(ports),
		named)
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
