//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestMain(m *testing.M) {
	before := snapshotBubbleInstances()
	code := m.Run()
	reapSuiteInstances(before)
	if reusedRoot != "" {
		_ = os.RemoveAll(reusedRoot)
	}
	os.Exit(code)
}

func snapshotBubbleInstances() map[string]struct{} {
	present := map[string]struct{}{}
	for _, name := range listBubbleInstanceNames() {
		present[name] = struct{}{}
	}
	return present
}

func listBubbleInstanceNames() []string {
	out, err := exec.Command("limactl", "list", "--json").Output()
	if err != nil {
		return nil
	}
	var names []string
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var entry struct {
			Name string `json:"name"`
		}
		if err := dec.Decode(&entry); err != nil {
			break
		}
		if strings.HasPrefix(entry.Name, "bubble-") {
			names = append(names, entry.Name)
		}
	}
	return names
}

func limaHome() string {
	if h := os.Getenv("LIMA_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".lima")
}

func reapSuiteInstances(before map[string]struct{}) {
	home := limaHome()
	for _, name := range listBubbleInstanceNames() {
		if _, existed := before[name]; existed {
			continue
		}
		hostagentPID := readHostagentPID(home, name)
		_ = exec.Command("limactl", "delete", "--force", name).Run()
		if hostagentPID > 0 {
			killIfAlive(hostagentPID)
		}
	}
}

func readHostagentPID(home, instance string) int {
	if home == "" {
		return 0
	}
	data, err := os.ReadFile(filepath.Join(home, instance, "ha.pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return pid
}

func killIfAlive(pid int) {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	if err := proc.Signal(syscall.Signal(0)); err != nil {
		return
	}
	_ = proc.Signal(syscall.SIGKILL)
}
