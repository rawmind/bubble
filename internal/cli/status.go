package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var inspectVM = vm.InspectInstance
var imageMarkerCur = vm.ImageMarkerIsCurrent
var imageMarkerSelection = vm.ImageMarkerSelection
var imageExists = vm.ImageExists
var isProvisioned = vm.IsProvisioned
var sessionContainerLogs = vm.SessionContainerLogs
var netExists = vm.NetworkExists

var statusLogFlag bool

func init() {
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

		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("bubble: error: could not determine current directory: %w", err)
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

		// Read outside the running guard: the marker is a host-side file, and
		// what a stopped sandbox's image carries is exactly as knowable as a
		// running one's. Failure posture matches imageMarkerCur's — a missing
		// or malformed marker degrades to "none", never to a status failure.
		presets := "none"
		if sel, selErr := imageMarkerSelection(cfg); selErr == nil && strings.TrimSpace(sel) != "" {
			presets = sanitizeInline(sel)
		}

		provisioned := "unknown"
		imageBuilt := "unknown"
		markerCurrent := "unknown"
		ownSession := "unknown"
		sharedSessions := "unknown"
		networkState := "unknown"
		composeSummary := "unknown"
		var composeServices []vm.ContainerRow

		if inst.State == "running" {
			if ok, provErr := isProvisioned(vmName); provErr == nil {
				provisioned = yesNo(ok)
			}
			if ok, markerErr := imageMarkerCur(vmName, cfg); markerErr == nil {
				markerCurrent = yesNo(ok)
			}
			if ok, imgErr := imageExists(vmName, cfg); imgErr == nil {
				imageBuilt = yesNo(ok)
			}
			if sessions, liveErr := listLiveSessions(vmName); liveErr == nil {
				ownSession = yesNo(slices.Contains(sessions, cfg.Name))
				sharedSessions = strconv.Itoa(len(sessions))
			}
			netName := vm.ProjectNetworkName(name)
			if ok, netErr := netExists(vmName, netName); netErr != nil {
				networkState = "unknown"
			} else if ok {
				networkState = netName + " (attached)"
			} else {
				networkState = "none"
			}

			composeProject := strings.TrimSuffix(netName, "_default")
			if rows, cerr := listVMContainers(vmName); cerr != nil {
				composeSummary = "unknown"
			} else {
				for _, r := range rows {
					if r.Project == composeProject && r.Service != "" {
						composeServices = append(composeServices, r)
					}
				}
				if len(composeServices) == 0 {
					composeSummary = "none"
				} else {
					composeSummary = fmt.Sprintf("%d running", len(composeServices))
				}
			}
		}

		out := cmd.OutOrStdout()
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintf(w, "Mode:\t%s\n", mode)
		fmt.Fprintf(w, "VM name:\t%s\n", vmName)
		fmt.Fprintf(w, "State:\t%s\n", inst.State)
		fmt.Fprintf(w, "Provisioned:\t%s\n", provisioned)
		fmt.Fprintf(w, "Image built:\t%s\n", imageBuilt)
		fmt.Fprintf(w, "Marker current:\t%s\n", markerCurrent)
		fmt.Fprintf(w, "Presets:\t%s\n", presets)
		fmt.Fprintf(w, "Own session live:\t%s\n", ownSession)
		fmt.Fprintf(w, "Compose:\t%s\n", composeSummary)
		for _, r := range composeServices {
			// sanitizeInline, not sanitizeField: these are tabwriter cells and a
			// compose service name comes from the project's own docker-compose.yml.
			// sanitizeField preserves \t and \n by design (it also serves
			// multi-line log bodies), and either one here shifts the column block
			// or forges an entire readout row — the same T-19-16 reasoning that
			// produced sanitizeInline for the Presets cell four lines above.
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
		fmt.Fprintf(w, "Patch file:\t%s\n", cfg.PatchFilePath())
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
		fmt.Fprintf(out, "\n=== container logs (bubble.session=%s) ===\n%s", cfg.Name, sanitizeConsole(tailLines(logs, 200)))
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

var consoleEscape = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")

func sanitizeConsole(data []byte) []byte {
	data = consoleEscape.ReplaceAll(data, nil)
	out := make([]byte, 0, len(data))
	for _, b := range data {
		if b == '\n' || b == '\t' || (b >= 0x20 && b != 0x7f) {
			out = append(out, b)
		}
	}
	return out
}

func tailLines(data []byte, n int) []byte {
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) <= n {
		return data
	}
	return bytes.Join(lines[len(lines)-n:], []byte("\n"))
}

// sanitizeField strips ANSI escapes and control bytes but deliberately KEEPS
// \t and \n, because sanitizeConsole also serves multi-line log bodies where
// those carry meaning. That makes it the wrong function for a tabwriter cell —
// every such call site uses sanitizeInline, and this remains as sanitizeInline's
// first half. It has no other non-test caller, which is why it lives here beside
// sanitizeInline and sanitizeConsole rather than in ls.go.
func sanitizeField(s string) string {
	return string(sanitizeConsole([]byte(s)))
}

// sanitizeInline is sanitizeField plus tab/newline flattening, for a value
// rendered into a single `Label:\tvalue` tabwriter cell.
//
// sanitizeField deliberately preserves \t and \n — it also serves multi-line
// log bodies — but either one inside a cell shifts every column on the line, so
// a hostile preset path could corrupt the whole readout (T-19-16). Plan 19-03's
// charset allowlist already makes such a path unacceptable at preflight; this
// is the defense in depth for a hand-edited marker (T-19-17).
//
// \r is not in the map: sanitizeConsole has already dropped it (0x0D is below
// 0x20 and is neither \n nor \t), so a case for it here could never fire and
// only suggested a second owner for a rule that has one.
func sanitizeInline(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return ' '
		}
		return r
	}, sanitizeField(s))
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
