package vm

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"bubble/internal/config"
	"bubble/internal/network"
	"bubble/internal/readout"
	"bubble/internal/subprocess"
)

//go:embed compose_paths.py
var composePathsProgram string

const composePathsPrefix = "bubble-compose-paths "
const composePinsDir = "/run/bubble/pins/"

type composePathsRequest struct {
	Action    string   `json:"action"`
	Project   string   `json:"project,omitempty"`
	Workspace string   `json:"workspace,omitempty"`
	Binds     []string `json:"binds"`
	Envs      []string `json:"envs"`
	Used      []string `json:"used"`
}

type safeComposePaths struct {
	Binds     map[string]string `json:"binds"`
	Envs      map[string]string `json:"envs"`
	Missing   []string          `json:"missing"`
	Kept      []string          `json:"kept"`
	Escaped   []string          `json:"escaped"`
	Unmounted []string          `json:"unmounted"`
	Lost      []string          `json:"lost"`
	Failed    []string          `json:"failed"`
}

func (p safeComposePaths) problems() []string {
	var problems []string
	for _, path := range p.Escaped {
		problems = append(problems, path+" → leads outside the workspace inside the sandbox, through a symlink")
	}
	return append(problems, p.Failed...)
}

func runComposePaths(vmName string, request composePathsRequest) (safeComposePaths, error) {
	var answer safeComposePaths
	data, err := json.Marshal(request)
	if err != nil {
		return answer, err
	}
	stdout, stderr, err := runShellOutput(vmName, "sudo", "/usr/bin/python3", "-I", "-c", composePathsProgram, string(data), composePathsProgram)
	if err != nil {
		return answer, subprocess.WrapExitError("Failed to prepare the compose file's paths inside the sandbox VM", stderr, err)
	}
	line, found := strings.CutPrefix(strings.TrimSpace(string(stdout)), composePathsPrefix)
	if !found || json.Unmarshal([]byte(line), &answer) != nil {
		return answer, errors.New("bubble: error: could not read the compose file's prepared paths from the sandbox VM")
	}
	return answer, nil
}

var secureComposePaths = prepareComposePaths

func prepareComposePaths(vmName, proj, vmWorkspace, artifact string, doc composeDoc) (safeComposePaths, error) {
	binds, envs := composeWorkspacePaths(doc)
	containers, err := composeContainers(vmName, proj, true)
	if err != nil {
		return safeComposePaths{}, err
	}
	users := pinUsers(containers, proj)
	paths, err := runComposePaths(vmName, composePathsRequest{Action: "up", Project: proj, Workspace: vmWorkspace, Binds: binds, Envs: envs, Used: sortedKeys(users)})
	if err != nil {
		return paths, err
	}
	if err := unmountedError(users, paths.Unmounted); err != nil {
		return paths, err
	}
	problems := paths.problems()
	required := requiredEnvFiles(doc)
	for _, path := range paths.Missing {
		if required[path] {
			problems = append(problems, "env_file "+path+" → is not a file in the sandbox")
		}
	}
	if len(problems) > 0 {
		return paths, composeRefusal(artifact, problems)
	}
	for _, path := range binds {
		if !strings.HasPrefix(paths.Binds[path], "/") {
			return paths, fmt.Errorf("bubble: error: the sandbox VM gave no safe path for %q", path)
		}
	}
	for _, path := range envs {
		if !strings.HasPrefix(paths.Envs[path], "/") {
			return paths, fmt.Errorf("bubble: error: the sandbox VM gave no safe path for %q", path)
		}
	}
	return paths, nil
}

func useSafeComposePaths(data []byte, paths safeComposePaths, artifact string) ([]byte, error) {
	root, err := plainCompose(data)
	if err != nil {
		return nil, composeParseError(artifact, err)
	}
	if services := composeChild(root, "services"); services != nil {
		for i := 1; i < len(services.Content); i += 2 {
			service := services.Content[i]
			if volumes := composeChild(service, "volumes"); volumes != nil {
				for _, volume := range volumes.Content {
					if err := useSafeBind(volume, paths.Binds); err != nil {
						return nil, err
					}
				}
			}
			if err := useSafeEnvFiles(composeChild(service, "env_file"), paths.Envs); err != nil {
				return nil, err
			}
		}
	}
	out, err := yaml.Marshal(root)
	if err != nil {
		return nil, composeParseError(artifact, err)
	}
	return out, nil
}

func composeChild(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func safePathFor(path string, safe map[string]string) (string, error) {
	if safe[path] == "" {
		return "", fmt.Errorf("bubble: error: no safe path was prepared for %q", path)
	}
	return safe[path], nil
}

func useSafeBind(volume *yaml.Node, binds map[string]string) error {
	source, problem := composeVolumeMount(*volume)
	if problem != "" {
		return errors.New("bubble: error: a volume entry " + problem)
	}
	if source == "" {
		return nil
	}
	safe, err := safePathFor(source, binds)
	if err != nil {
		return err
	}
	if volume.Kind == yaml.ScalarNode {
		*volume = *plainComposeString(safe + strings.TrimPrefix(volume.Value, source))
		return nil
	}
	*composeChild(volume, "source") = *plainComposeString(safe)
	return nil
}

func useSafeEnvFiles(node *yaml.Node, envs map[string]string) error {
	if node == nil || node.Tag == "!!null" {
		return nil
	}
	entries := []*yaml.Node{node}
	if node.Kind == yaml.SequenceNode {
		entries = node.Content
	}
	for _, entry := range entries {
		if entry.Kind == yaml.MappingNode {
			entry = composeChild(entry, "path")
		}
		if entry == nil {
			return errors.New("bubble: error: an env_file entry could not be read")
		}
		safe, err := safePathFor(entry.Value, envs)
		if err != nil {
			return err
		}
		*entry = *plainComposeString(safe)
	}
	return nil
}

var refreshComposePaths = refreshPinnedPaths

func refreshPinnedPaths(vmName string, cfg config.Config) error {
	proj := network.ComposeProject(cfg.Name)
	vmWorkspace, err := workspaceDestFor(vmName, cfg)
	if err != nil {
		return err
	}
	containers, err := composeContainers(vmName, proj, true)
	if err != nil {
		return err
	}
	old := map[string]bool{}
	for _, c := range containers {
		for _, mount := range c.Spec.Mounts {
			if withinDir(vmWorkspace, mount.Source) && mount.Source != vmWorkspace {
				old[c.Labels["com.docker.compose.service"]] = true
			}
		}
	}
	if len(old) > 0 {
		return fmt.Errorf("bubble: error: an older bubble started these compose services: %s. The sandbox could swap the folders they mount, so bubble does not restart them. Run `bubble compose up` to recreate them; named volumes are kept", strings.Join(sortedKeys(old), ", "))
	}
	users := pinUsers(containers, proj)
	paths, err := runComposePaths(vmName, composePathsRequest{Action: "refresh", Project: proj, Used: sortedKeys(users)})
	if err != nil {
		return err
	}
	for _, kept := range paths.Kept {
		fmt.Fprintf(warnSink, "bubble: warning: a service mounts %s; it keeps what it had before\n", readout.Inline(kept))
	}
	if problems := paths.problems(); len(problems) > 0 {
		return fmt.Errorf("bubble: error: the services mount paths that cannot be used now: %s. Bring them back in the sandbox, or run `bubble compose up`", readout.Inline(strings.Join(problems, "; ")))
	}
	if err := unmountedError(users, paths.Unmounted); err != nil {
		return err
	}
	if len(paths.Lost) > 0 {
		return fmt.Errorf("bubble: error: bubble can no longer renew the folders that these compose services mount: %s. Run `bubble compose down`, then `bubble compose up`; named volumes are kept", servicesOf(users, paths.Lost))
	}
	return nil
}

var settleComposePaths = settlePinnedPaths

func settlePinnedPaths(vmName, proj string) error {
	containers, err := composeContainers(vmName, proj, true)
	if err != nil {
		return err
	}
	users := pinUsers(containers, proj)
	paths, err := runComposePaths(vmName, composePathsRequest{Action: "settle", Project: proj, Used: sortedKeys(users)})
	if err != nil {
		return err
	}
	return unmountedError(users, paths.Unmounted)
}

func pinUsers(containers []composeContainer, proj string) map[string]string {
	users := map[string]string{}
	for _, c := range containers {
		for _, mount := range c.Spec.Mounts {
			if strings.HasPrefix(mount.Source, composePinsDir+proj+"/") {
				users[mount.Source] = c.Labels["com.docker.compose.service"]
			}
		}
	}
	return users
}

func unmountedError(users map[string]string, unmounted []string) error {
	if len(unmounted) == 0 {
		return nil
	}
	return fmt.Errorf("bubble: error: these compose services may see an empty folder in place of one they mount: %s. An earlier command was probably interrupted, or ran while the stack was starting. Run `bubble compose down`, then `bubble compose up`; named volumes are kept, but what the services wrote to the empty folder is lost", servicesOf(users, unmounted))
}

func servicesOf(users map[string]string, targets []string) string {
	services := map[string]bool{}
	for _, target := range targets {
		services[users[target]] = true
	}
	return readout.Inline(strings.Join(sortedKeys(services), ", "))
}

func requiredEnvFiles(doc composeDoc) map[string]bool {
	required := map[string]bool{}
	for _, service := range doc.Services {
		entries := []*yaml.Node{&service.EnvFile}
		if service.EnvFile.Kind == yaml.SequenceNode {
			entries = service.EnvFile.Content
		}
		for _, entry := range entries {
			if entry.Kind == yaml.ScalarNode {
				required[entry.Value] = true
				continue
			}
			path, optional := composeChild(entry, "path"), composeChild(entry, "required")
			if path != nil && (optional == nil || !strings.EqualFold(optional.Value, "false")) {
				required[path.Value] = true
			}
		}
	}
	return required
}

var stopLeftoverCompose = func(vmName, proj string) error {
	_, err := runComposePaths(vmName, composePathsRequest{Action: "stop", Project: proj})
	if err != nil {
		return fmt.Errorf("bubble: error: could not end an earlier compose command of this project that may still be running in the sandbox VM; try again in a minute: %w", err)
	}
	return nil
}

func startComposeChange(vmName string, cfg config.Config) (release func(), err error) {
	release, err = acquireComposeLock(cfg)
	if err != nil {
		return nil, err
	}
	if err := stopLeftoverCompose(vmName, network.ComposeProject(cfg.Name)); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

var dropComposePaths = func(vmName, proj string) error {
	_, err := runComposePaths(vmName, composePathsRequest{Action: "drop", Project: proj})
	return err
}

type volumeClaim struct {
	name     string
	key      string
	external bool
}

func composeVolumeClaims(doc composeDoc, proj string) ([]volumeClaim, error) {
	var claims []volumeClaim
	for _, key := range sortedKeys(doc.Volumes) {
		volume, _, err := decodeComposeVolume(doc.Volumes[key])
		if err != nil {
			return nil, err
		}
		claim := volumeClaim{key: key, name: volume.Name, external: volume.External.Value == "true"}
		if claim.name == "" {
			claim.name = proj + "_" + key
			if claim.external {
				claim.name = key
			}
		}
		claims = append(claims, claim)
	}
	return claims, nil
}

var claimComposeVolumes = claimSharedVolumes

func claimSharedVolumes(vmName, proj, artifact string, doc composeDoc) error {
	claims, err := composeVolumeClaims(doc, proj)
	if err != nil {
		return err
	}
	var problems []string
	for _, claim := range claims {
		if !claim.external {
			_, stderr, err := runShellOutput(vmName, "sudo", "nerdctl", "volume", "create",
				"--label", "com.docker.compose.project="+proj, "--label", "com.docker.compose.volume="+claim.key, claim.name)
			if err != nil {
				return subprocess.WrapExitError(fmt.Sprintf("Failed to create the volume %s", claim.name), stderr, err)
			}
		}
		owner, exists, err := volumeOwner(vmName, claim.name)
		switch {
		case err != nil:
			return err
		case !exists:
			problems = append(problems, fmt.Sprintf("volume %q → the external volume %q does not exist", claim.key, claim.name))
		case owner == "":
			problems = append(problems, fmt.Sprintf("volume %q → %q was not made by this project, and projects in the shared VM cannot use each other's data", claim.key, claim.name))
		case owner != proj:
			problems = append(problems, fmt.Sprintf("volume %q → %q belongs to the project %s; use another name", claim.key, claim.name, owner))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return composeRefusal(artifact, problems)
	}
	return nil
}

func volumeOwner(vmName, name string) (owner string, exists bool, err error) {
	stdout, stderr, err := runShellOutput(vmName, "sudo", "nerdctl", "volume", "inspect", name)
	if err != nil {
		message := strings.ToLower(string(stderr))
		if strings.Contains(message, "not found") || strings.Contains(message, "no such volume") {
			return "", false, nil
		}
		return "", false, subprocess.WrapExitError(fmt.Sprintf("Failed to inspect the volume %s", name), stderr, err)
	}
	var volumes []struct {
		Name   string
		Labels map[string]string
	}
	if err := json.Unmarshal(stdout, &volumes); err != nil || len(volumes) != 1 || volumes[0].Name != name {
		return "", false, fmt.Errorf("bubble: error: could not read who the volume %s belongs to", name)
	}
	return volumes[0].Labels["com.docker.compose.project"], true, nil
}
