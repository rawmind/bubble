package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/containerd/log"
	"github.com/sirupsen/logrus"
)

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "composeparser:", err)
		os.Exit(2)
	}
}

func readJSON(path string, into any) {
	data, err := os.ReadFile(path)
	fail(err)
	fail(json.Unmarshal(data, into))
}

func writeGenerated(dir string, seed uint64, count int) {
	data, err := json.Marshal(generate(seed, count))
	fail(err)
	fail(os.WriteFile(filepath.Join(dir, "cases.json"), data, 0o600))
}

func newWorkspace(root string, worker int) (workspace, stage string) {
	base, err := filepath.EvalSymlinks(root)
	fail(err)
	workspace = filepath.Join(base, fmt.Sprintf("workspace-%d", worker))
	stage = filepath.Join(base, fmt.Sprintf("stage-%d", worker))
	for _, dir := range []string{filepath.Join(workspace, "data"), filepath.Join(workspace, "config", "app"), stage} {
		fail(os.MkdirAll(dir, 0o700))
	}
	for _, file := range []string{"app.env", "config/app.env"} {
		fail(os.WriteFile(filepath.Join(workspace, file), []byte("FROM_FILE=1\n"), 0o600))
	}
	return workspace, stage
}

var quoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

func kind(problem string) string {
	return quoted.ReplaceAllString(problem, "…")
}

func compare(dir string, examples int) bool {
	var cases []testCase
	var verdicts []verdict
	readJSON(filepath.Join(dir, "cases.json"), &cases)
	readJSON(filepath.Join(dir, "verdicts.json"), &verdicts)
	if len(cases) != len(verdicts) {
		fail(fmt.Errorf("%d cases but %d verdicts", len(cases), len(verdicts)))
	}
	os.Clearenv()
	fail(os.Setenv("HOME", "/root"))
	fail(os.Setenv("PATH", "/usr/bin:/bin"))
	log.L.Logger.SetOutput(io.Discard)
	logrus.SetOutput(io.Discard)

	outcomes := make([]outcome, len(cases))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for worker := range runtime.NumCPU() / 2 {
		workspace, stage := newWorkspace(dir, worker)
		wg.Go(func() {
			for i := range jobs {
				outcomes[i] = judge(workspace, stage, cases[i].Env, verdicts[i])
			}
		})
	}
	accepted, refused := 0, 0
	for i, v := range verdicts {
		if v.Refusal != "" {
			refused++
			continue
		}
		accepted++
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	started, containers := 0, 0
	rejections := map[string]int{}
	problems := map[string][]int{}
	unsafe := 0
	for i, o := range outcomes {
		containers += o.containers
		if o.containers > 0 {
			started++
		}
		if o.rejected != "" {
			reason, _, _ := strings.Cut(o.rejected, ":")
			rejections[reason]++
		}
		if len(o.problems) > 0 {
			unsafe++
		}
		seen := map[string]bool{}
		for _, problem := range o.problems {
			if k := kind(problem); !seen[k] {
				seen[k] = true
				problems[k] = append(problems[k], i)
			}
		}
	}
	fmt.Printf("cases: %d\nrefused by bubble: %d\naccepted by bubble: %d\n", len(cases), refused, accepted)
	fmt.Printf("  checked down to nerdctl run options: %d files, %d containers\n", started, containers)
	fmt.Printf("  rejected by nerdctl, fully or in part: %v\n", rejections)
	fmt.Printf("accepted but unsafe: %d\n", unsafe)

	kinds := make([]string, 0, len(problems))
	for k := range problems {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(a, b int) bool { return len(problems[kinds[a]]) > len(problems[kinds[b]]) })
	for _, k := range kinds {
		ids := problems[k]
		sort.Slice(ids, func(a, b int) bool { return len(cases[ids[a]].Compose) < len(cases[ids[b]].Compose) })
		fmt.Printf("\n%d × %s\n", len(ids), k)
		for _, id := range ids[:min(examples, len(ids))] {
			fmt.Printf("  case %d, .env %q\n    %s\n", id, cases[id].Env, strings.Join(outcomes[id].problems, "\n    "))
			fmt.Printf("    ---\n    %s\n", strings.ReplaceAll(strings.TrimSpace(cases[id].Compose), "\n", "\n    "))
		}
	}
	return unsafe == 0 && started > 0
}

func main() {
	dir := flag.String("dir", "", "folder for the cases and results")
	seed := flag.Uint64("seed", 1, "seed for the generated files")
	count := flag.Int("count", 20000, "number of files to generate")
	examples := flag.Int("examples", 1, "examples to print per problem")
	flag.Parse()
	switch flag.Arg(0) {
	case "generate":
		writeGenerated(*dir, *seed, *count)
	case "compare":
		if !compare(*dir, *examples) {
			os.Exit(1)
		}
	default:
		fail(fmt.Errorf("use generate or compare"))
	}
}
