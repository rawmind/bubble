package cli

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"

	"bubble/internal/preset"
)

var listPresets = preset.List

var presetsCmd = &cobra.Command{
	Use:   "presets",
	Short: "List the tool presets --preset can select",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

var presetsLsCmd = &cobra.Command{
	Use:     "ls",
	Aliases: []string{"list"},
	Short:   "List the presets --preset can select by name, and where each comes from",
	Long: `List every preset that "--preset <name>" can find: preset files in the current
folder, in ~/.config/bubble/presets/, and the built-ins.

STATUS says what "--preset <name>" does with each:
  used     this is the one it selects
  hidden   another place with the same name comes first
  refused  a file in the current folder that would replace a built-in or one of
           your presets; select it by path (--preset ./<file>) to use it
  blocked  not reachable by name until the refused or invalid file is dealt with
  invalid  the file does not load; the reason is listed below the table`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("bubble: error: could not determine current directory: %w", err)
		}
		writePresetList(cmd.OutOrStdout(), listPresets(cwd))
		return nil
	},
}

func writePresetList(out io.Writer, rows []preset.Listing) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tFROM\tSTATUS\tPATH")
	var problems []preset.Listing
	for _, r := range rows {
		path := r.Path
		if path == "" {
			path = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", presetText(r.Name), r.From, r.Status, presetText(path))
		if r.Problem != "" {
			problems = append(problems, r)
		}
	}
	_ = w.Flush()
	if len(problems) == 0 {
		return
	}
	fmt.Fprintln(out, "\nProblems:")
	for _, r := range problems {
		fmt.Fprintf(out, "  %s (%s):\n", presetText(r.Name), r.From)
		for _, line := range strings.Split(strings.TrimPrefix(r.Problem, "bubble: error: "), "\n") {
			if line = strings.TrimSpace(presetText(line)); line != "" {
				fmt.Fprintf(out, "    %s\n", line)
			}
		}
	}
}

func presetText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, sanitizeInline(s))
}

func completePresetNames(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, cobra.ShellCompDirectiveDefault
	}
	var chosen []string
	if cmd != nil {
		chosen, _ = cmd.Flags().GetStringArray("preset")
	}
	var names []string
	for _, n := range preset.CompletionNames(cwd) {
		if strings.HasPrefix(n, toComplete) && !slices.Contains(chosen, n) {
			names = append(names, n)
		}
	}
	return names, cobra.ShellCompDirectiveDefault
}

func init() {
	presetsCmd.AddCommand(presetsLsCmd)
	rootCmd.AddCommand(presetsCmd)
}
