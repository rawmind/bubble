package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/network"
	"bubble/internal/readout"
	"bubble/internal/vm"
	"bubble/internal/workspace"
)

var inspectVM = vm.InspectInstance
var imageMarkerCur = vm.ImageMarkerIsCurrent
var imageMarkerSelection = vm.ImageMarkerSelection
var imageExists = vm.ImageExists
var isProvisioned = vm.IsProvisioned
var sessionContainerLogs = vm.SessionContainerLogs
var netExists = func(vmName, name string) (bool, error) { return network.Exists(vm.Guest(vmName), name) }
var workspaceStateProbe = vm.WorkspaceState

var statusLogFlag bool

const statusUnknown = "unknown"
const statusNone = "none"

func init() {
	addWorkspaceFlag(statusCmd)
	statusCmd.Flags().BoolVar(&statusLogFlag, "log", false, "also print host log files (bubble.log, setup.log, build.log) and, when running, a tail of in-VM logs")
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Report the sandbox VM/image/session state and key paths (read-only)",
	Long: `Report, without mutating anything, the sandbox VM state, image and
session state, shared-vs-per-project mode and VM name, key paths, and
resource sizing for the current project.

status never creates, starts, builds, or destroys anything. It exits 0
regardless of sandbox state; a non-zero exit means the inspection itself
failed (for example, limactl is unavailable).

With --log it also prints the host log files and, when the VM is running,
a read-only tail of the VM console and this project's container logs.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkPreflight(); err != nil {
			return err
		}

		cwd, err := projectFolder(cmd)
		if err != nil {
			return err
		}

		name, err := naming.NameWithPostfix(cwd)
		if err != nil {
			return err
		}

		cfg, err := newConfig(name)
		if err != nil {
			return err
		}

		binding, hasBinding, err := config.ReadBinding(cfg)
		if err != nil {
			return err
		}

		vmName := name
		mode := config.BindingModePerProject
		if hasBinding && binding.Mode == config.BindingModeShared {
			vmName = vm.SharedVMName
			mode = config.BindingModeShared
		}

		inst, err := inspectVM(vmName)
		if err != nil {
			return err
		}

		presets := statusNone
		if sel, selErr := imageMarkerSelection(cfg); selErr == nil && strings.TrimSpace(sel) != "" {
			presets = sanitizeInline(sel)
		}

		provisioned := statusUnknown
		imageBuilt := statusUnknown
		markerCurrent := statusUnknown
		ownSession := statusUnknown
		workspaceState := statusUnknown
		sharedSessions := statusUnknown
		networkState := statusUnknown
		composeSummary := statusUnknown
		var composeServices []vm.ContainerRow

		if inst.State == "running" {
			ok, provErr := isProvisioned(vmName)
			if errors.Is(provErr, vm.ErrVMNotAnswering) {
				return provErr
			}
			if provErr == nil {
				provisioned = yesNo(ok)
			}
			if ok, markerErr := imageMarkerCur(vmName, cfg); markerErr == nil {
				markerCurrent = yesNo(ok)
			}
			ok, imgErr := imageExists(vmName, cfg)
			if errors.Is(imgErr, vm.ErrVMNotAnswering) {
				return imgErr
			}
			if imgErr == nil {
				imageBuilt = yesNo(ok)
			}
			sessions, liveErr := listLiveSessions(vmName)
			if errors.Is(liveErr, vm.ErrVMNotAnswering) {
				return liveErr
			}
			if liveErr == nil {
				ownSession = yesNo(slices.Contains(sessions, cfg.Name))
				sharedSessions = strconv.Itoa(len(sessions))
			}
			state, wsErr := workspaceStateProbe(vmName, cfg)
			if errors.Is(wsErr, vm.ErrVMNotAnswering) {
				return wsErr
			}
			if wsErr == nil {
				workspaceState = state
			}
			netName := network.ComposeNetwork(name)
			ok, netErr := netExists(vmName, netName)
			if errors.Is(netErr, vm.ErrVMNotAnswering) {
				return netErr
			}
			if netErr != nil {
				networkState = statusUnknown
			} else if ok {
				networkState = netName + " (attached)"
			} else {
				networkState = statusNone
			}

			composeProject := strings.TrimSuffix(netName, "_default")
			rows, cerr := listVMContainers(vmName)
			if errors.Is(cerr, vm.ErrVMNotAnswering) {
				return cerr
			}
			if cerr != nil {
				composeSummary = statusUnknown
			} else {
				for _, r := range rows {
					if r.Project == composeProject && r.Service != "" {
						composeServices = append(composeServices, r)
					}
				}
				if len(composeServices) == 0 {
					composeSummary = statusNone
				} else {
					composeSummary = fmt.Sprintf("%d running", len(composeServices))
				}
			}
		}

		out := cmd.OutOrStdout()
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		if named := workspace.NamesBySandbox()[name]; named != "" {
			fmt.Fprintf(w, "Named workspace:\t%s\n", named)
		}
		fmt.Fprintf(w, "Mode:\t%s\n", mode)
		fmt.Fprintf(w, "VM name:\t%s\n", vmName)
		fmt.Fprintf(w, "State:\t%s\n", inst.State)
		fmt.Fprintf(w, "Provisioned:\t%s\n", provisioned)
		fmt.Fprintf(w, "Image built:\t%s\n", imageBuilt)
		fmt.Fprintf(w, "Marker current:\t%s\n", markerCurrent)
		fmt.Fprintf(w, "Presets:\t%s\n", presets)
		fmt.Fprintf(w, "Own session live:\t%s\n", ownSession)
		fmt.Fprintf(w, "Workspace:\t%s\n", sanitizeInline(workspaceState))
		if repos, has, reposErr := config.ReadRepos(cfg); reposErr != nil {
			fmt.Fprintf(w, "Repos:\t%s\n", statusUnknown)
		} else if has {
			fmt.Fprintf(w, "Repos:\t~/bubble/%s (main, writable)\n", repos.Main)
			for _, repo := range repos.Added {
				fmt.Fprintf(w, "  ~/bubble/%s\t%s, from %s\n", repo.Name, repo.Mode(), sanitizeInline(repo.Path))
			}
		}
		fmt.Fprintf(w, "Compose:\t%s\n", composeSummary)
		for _, r := range composeServices {
			fmt.Fprintf(w, "  %s\t%s\n", sanitizeInline(r.Service), sanitizeInline(r.Status))
		}
		fmt.Fprintf(w, "Compose network:\t%s\n", networkState)
		if mode == config.BindingModeShared {
			fmt.Fprintf(w, "Shared live sessions:\t%s\n", sharedSessions)
		}
		fmt.Fprintf(w, "CPUs:\t%s\n", orUnknown(inst.CPUs))
		fmt.Fprintf(w, "Memory:\t%s\n", orUnknown(inst.Memory))
		fmt.Fprintf(w, "Disk:\t%s\n", orUnknown(inst.Disk))
		fmt.Fprintf(w, "Sandbox dir:\t%s\n", cfg.SandboxDir)
		fmt.Fprintf(w, "Output/export dir:\t%s\n", cfg.OutputDir())
		if patches := statusPatchFiles(cfg); len(patches) > 0 {
			fmt.Fprintf(w, "Patch files:\t%s\n", strings.Join(patches, ", "))
		} else {
			fmt.Fprintf(w, "Patch file:\t%s\n", cfg.PatchFilePath())
		}
		fmt.Fprintf(w, "Log file:\t%s\n", cfg.LogFilePath())
		fmt.Fprintf(w, "Image marker:\t%s\n", cfg.ImageBuiltMarkerPath())
		w.Flush()

		if mode == config.BindingModeShared {
			if exists, existsErr := perProjectVMExists(name); existsErr == nil && exists {
				fmt.Fprintf(out, "note: per-project VM %s still exists and consumes resources — remove it with `bubble destroy` if unneeded\n", name)
			}
		}

		if statusLogFlag {
			printLogs(out, cfg, vmName, inst.State)
		}

		return nil
	},
}

func printLogs(out io.Writer, cfg config.Config, vmName, state string) {
	for _, p := range []string{cfg.LogFilePath(), cfg.SetupLogPath(), cfg.BuildLogPath()} {
		printHostLog(out, p, 0, false)
	}

	if state != "running" {
		return
	}

	if home, err := os.UserHomeDir(); err == nil {
		printHostLog(out, filepath.Join(home, ".lima", vmName, "serialv.log"), 200, true)
	}

	if logs, err := sessionContainerLogs(vmName, cfg.Name); err == nil && len(logs) > 0 {
		tail := tailLines(logs, 200)
		shown := bytes.Count(tail, []byte(vm.SessionLogDelimiterPrefix))
		fmt.Fprintf(out, "\n=== logs from %d live container(s) (bubble.session=%s) ===\n%s",
			shown, cfg.Name, sanitizeConsole(tail))
	}
}

func printHostLog(out io.Writer, path string, tail int, sanitize bool) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bubble: warning: could not read %s: %v\n", path, err)
		return
	}
	if tail > 0 {
		data = tailLines(data, tail)
	}
	if sanitize {
		data = sanitizeConsole(data)
	}
	fmt.Fprintf(out, "\n=== %s ===\n%s", path, data)
}

func sanitizeConsole(data []byte) []byte { return readout.Console(data) }

func tailLines(data []byte, n int) []byte {
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) <= n {
		return data
	}
	return bytes.Join(lines[len(lines)-n:], []byte("\n"))
}

func sanitizeField(s string) string { return readout.Field(s) }

func sanitizeInline(s string) string { return readout.Inline(s) }

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func orUnknown(s string) string {
	if s == "" {
		return statusUnknown
	}
	return s
}

func statusPatchFiles(cfg config.Config) []string {
	repos, has, err := config.ReadRepos(cfg)
	if err != nil || !has {
		return nil
	}
	withRepos := cfg
	withRepos.MainRepo, withRepos.AddedRepos = repos.Main, repos.Added
	names := withRepos.WritableRepos()
	if len(names) < 2 {
		return nil
	}
	var paths []string
	for _, name := range names {
		paths = append(paths, withRepos.RepoPatchFilePath(name))
	}
	return paths
}
