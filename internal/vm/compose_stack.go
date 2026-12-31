package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"bubble/internal/config"
	"bubble/internal/network"
	"bubble/internal/subprocess"
)

var composeServiceName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

type composeContainer struct {
	ID        string
	CreatedAt time.Time
	Labels    map[string]string
	Spec      struct {
		Mounts []struct {
			Source string `json:"source"`
		} `json:"mounts"`
	}
	Runtime struct {
		Options struct {
			Value string `json:"value"`
		}
	}
}

func composeContainers(vmName, proj string, all bool) ([]composeContainer, error) {
	args := []string{"sudo", "nerdctl", "ps", "-q", "--no-trunc", "--filter", "label=com.docker.compose.project=" + proj}
	if all {
		args = append(args, "-a")
	}
	stdout, stderr, err := runShellOutput(vmName, args...)
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to list the compose stack's containers", stderr, err)
	}
	ids := strings.Fields(string(stdout))
	if len(ids) == 0 {
		return nil, nil
	}
	stdout, stderr, err = runShellOutput(vmName, append([]string{"sudo", "nerdctl", "inspect", "--mode=native"}, ids...)...)
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to inspect the compose stack's containers", stderr, err)
	}
	var containers []composeContainer
	if err := json.Unmarshal(stdout, &containers); err != nil {
		return nil, fmt.Errorf("bubble: error: could not read the compose stack's containers: %w", err)
	}
	if len(containers) != len(ids) {
		return nil, errors.New("bubble: error: the compose stack's containers changed while bubble was reading them — retry")
	}
	return containers, nil
}

var composeStackServices = readComposeStackServices

func readComposeStackServices(vmName, proj string) ([]string, error) {
	containers, err := composeContainers(vmName, proj, true)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(containers, func(i, j int) bool { return containers[i].CreatedAt.Before(containers[j].CreatedAt) })
	var services []string
	seen := map[string]bool{}
	for _, c := range containers {
		name := c.Labels["com.docker.compose.service"]
		if composeServiceName.MatchString(name) && !seen[name] {
			seen[name] = true
			services = append(services, name)
		}
	}
	return services, nil
}

var composeStackVolumes = readComposeStackVolumes

func readComposeStackVolumes(vmName, proj string) ([]string, error) {
	stdout, stderr, err := runShellOutput(vmName, "sudo", "nerdctl", "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+proj)
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to list the compose stack's volumes", stderr, err)
	}
	volumes := strings.Fields(string(stdout))
	for _, name := range volumes {
		if !composeVolumeName.MatchString(name) {
			return nil, fmt.Errorf("bubble: error: could not read the compose stack's volumes: %q is not a volume name", name)
		}
	}
	return volumes, nil
}

func composeStackFile(services, volumes []string, netName string, ordered bool) ([]byte, error) {
	if len(services) == 0 {
		services = []string{"none"}
	}
	definitions := map[string]any{}
	for i, name := range services {
		definition := map[string]any{"image": "unused"}
		if ordered && i > 0 {
			definition["depends_on"] = []string{services[i-1]}
		}
		definitions[name] = definition
	}
	file := map[string]any{
		"services": definitions,
		"networks": map[string]any{"default": map[string]any{"name": netName}},
	}
	if len(volumes) > 0 {
		named := map[string]any{}
		for i, name := range volumes {
			named[fmt.Sprintf("v%d", i)] = map[string]any{"name": name}
		}
		file["volumes"] = named
	}
	data, err := json.Marshal(file)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not describe the compose stack: %w", err)
	}
	return data, nil
}

func stageComposeStack(vmName string, cfg config.Config, services, volumes []string, ordered bool) (argv []string, cleanup func(), err error) {
	data, err := composeStackFile(services, volumes, network.ComposeNetwork(cfg.Name), ordered)
	if err != nil {
		return nil, nil, err
	}
	proj := network.ComposeProject(cfg.Name)
	staged, _, cleanup, err := stageComposeFiles(vmName, proj, data, nil)
	if err != nil {
		return nil, nil, err
	}
	return []string{"sudo", "nerdctl", "compose", "-p", proj, "-f", staged, "--project-directory", stagedComposeDir(staged)}, cleanup, nil
}

func requireComposeService(services []string, requested string) error {
	if len(services) == 0 {
		return errors.New("bubble: error: this project has no compose services in the sandbox — run `bubble compose up` first")
	}
	if requested == "" {
		return nil
	}
	for _, name := range services {
		if name == requested {
			return nil
		}
	}
	return fmt.Errorf("bubble: error: the compose stack has no service %q; it has: %s", requested, strings.Join(services, ", "))
}
