package cli

import (
	"errors"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/network"
	"bubble/internal/vm"
)

var readNetworkLog = func(vmName string, cfg config.Config) (network.Log, error) {
	return network.ReadLog(vm.Guest(vmName), cfg)
}

var networkLogBlocked bool
var networkLogTail int

var networkCmd = &cobra.Command{
	Use:   "network",
	Short: "Show what the sandbox asked for on the network",
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

var networkLogCmd = &cobra.Command{
	Use:   "log",
	Short: "List the sites the sandbox asked for, and which were blocked (read-only)",
	Long: `List the requests of this project's sandbox, oldest first: the time, whether the
request was allowed, the site, and how much was sent and received.

Every session is logged, unless BUBBLE_NETWORK_LOG=off is set on your Mac or bubble warned
that it could not start the log. With allow:, BUBBLE_NETWORK_LOG=off has no effect. The log is
written outside the sandbox, so the agent cannot edit it. It holds sites, addresses and sizes,
never paths or content.

  open      the workspace has no allow:, so nothing is blocked. The address in brackets is
            where the connection went; the name is what the program in the sandbox called
            it, and it can lie. Without a name, only the address is shown
  allowed   the site is in allow:
  blocked   the site or port is not allowed. "through X" means that the connection
            asked for X, which is allowed, and then named another site
  failed    the site did not answer, or the request was broken

A "-" for the sizes means that the connection is still open, or that its end was not seen.
Without allow:, sizes include packet headers, and lookups at the DNS server of the VM are not
logged. With allow:, programs that do not use the proxy have no network and leave no trace
here.

Site names come from the sandbox and are untrusted.

Examples:
  bubble network log --ws acme
  bubble network log --ws acme --blocked`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if networkLogTail < 0 {
			return errors.New("bubble: error: --tail must be 0 or more")
		}
		if err := checkPreflight(); err != nil {
			return err
		}
		target, err := lookupProjectSandbox(cmd)
		if err != nil {
			return err
		}
		inst, err := inspectVM(target.vmName)
		if err != nil {
			return err
		}
		if inst.State != "running" {
			return fmt.Errorf("bubble: error: the network log is in sandbox VM %s, which is not running (state: %s); start it with `bubble shell`", target.vmName, inst.State)
		}
		log, err := readNetworkLog(target.vmName, target.cfg)
		if err != nil {
			return err
		}
		return printNetworkLog(cmd.OutOrStdout(), cmd.ErrOrStderr(), log, networkLogBlocked, networkLogTail)
	},
}

func init() {
	addWorkspaceFlag(networkLogCmd)
	networkLogCmd.Flags().BoolVar(&networkLogBlocked, "blocked", false, "show only blocked requests")
	networkLogCmd.Flags().IntVar(&networkLogTail, "tail", 100, "number of latest requests to show (0 shows all)")
	networkCmd.AddCommand(networkLogCmd)
	rootCmd.AddCommand(networkCmd)
}

func printNetworkLog(out, notes io.Writer, log network.Log, onlyBlocked bool, tail int) error {
	if log.Unreadable > 0 {
		fmt.Fprintf(notes, "bubble: warning: %d line(s) of the network log could not be read and are not shown\n", log.Unreadable)
	}
	if log.Truncated {
		fmt.Fprintln(notes, "bubble: warning: the network log is too long to read in full; the oldest entries are not shown")
	}
	if !log.Lost.IsZero() {
		fmt.Fprintf(notes, "bubble: warning: some connections or their sizes are missing from the log, last at %s; the sandbox opened too many at once, or the log restarted\n", log.Lost.Local().Format("2006-01-02 15:04:05"))
	}
	requests := log.Requests
	if onlyBlocked {
		requests = nil
		for _, r := range log.Requests {
			if r.Result == network.Blocked {
				requests = append(requests, r)
			}
		}
	}
	if len(requests) == 0 {
		if onlyBlocked && len(log.Requests) > 0 {
			fmt.Fprintln(notes, "bubble: no blocked requests in the log")
		} else {
			fmt.Fprintln(notes, "bubble: the network log is empty; sessions started by an older bubble, or with BUBBLE_NETWORK_LOG=off, are not logged")
		}
		return nil
	}
	if tail > 0 && len(requests) > tail {
		fmt.Fprintf(notes, "bubble: showing the latest %d of %d requests; --tail 0 shows all\n", tail, len(requests))
		requests = requests[len(requests)-tail:]
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TIME\tRESULT\tSENT\tRECEIVED\tSITE")
	for _, r := range requests {
		sent, received := "-", "-"
		if r.Ended {
			sent, received = byteCount(r.Sent), byteCount(r.Received)
		}
		site := "(unreadable request)"
		switch {
		case r.Site != "":
			site = r.Site + ":" + r.Port
		case r.Address != "":
			site = r.Address + ":" + r.Port
		}
		if r.UDP {
			site += "/udp"
		}
		if r.Site != "" && r.Address != "" && r.Site != r.Address {
			site += " (" + r.Address + ")"
		}
		site = sanitizeInline(site)
		if r.AskedFor != "" {
			site += " (through " + sanitizeInline(r.AskedFor) + ")"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Time.Local().Format("2006-01-02 15:04:05"), r.Result, sent, received, site)
	}
	return w.Flush()
}

func byteCount(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	size := float64(n)
	for _, unit := range []string{"KiB", "MiB"} {
		size /= 1024
		if size < 1024 {
			return fmt.Sprintf("%.1f %s", size, unit)
		}
	}
	return fmt.Sprintf("%.1f GiB", size/1024)
}
