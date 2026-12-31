package vm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	composeMaxDepth = 128
	composeMaxNodes = 100000
)

var composeVolumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)

var composeShortVolume = regexp.MustCompile(`^(?:([^:\x00-\x1f]+):(/[^:\x00-\x1f]*)(?::[a-zA-Z,]+)?|/[^:\x00-\x1f]*)$`)

var allowedComposeKeys = stringSet("name", "networks", "services", "version", "volumes")

var allowedComposeServiceKeys = stringSet(
	"attach", "cap_drop", "command", "container_name", "cpu_period", "cpu_quota", "cpu_shares", "cpus", "cpuset",
	"depends_on", "deploy", "dns", "dns_opt", "dns_search", "domainname", "entrypoint", "env_file", "environment",
	"expose", "extra_hosts", "healthcheck", "hostname", "image", "init", "labels", "links", "logging", "mem_limit",
	"mem_reservation", "mem_swappiness", "memswap_limit", "networks", "pids_limit", "platform", "ports", "profiles",
	"pull_policy", "read_only", "restart", "scale", "shm_size", "stdin_open", "stop_grace_period", "stop_signal",
	"tmpfs", "tty", "ulimits", "user", "volumes", "working_dir",
)

var allowedComposeVolumeKeys = stringSet("driver", "external", "labels", "name")

var reservedLabelPrefixes = []string{
	"bubble.", "com.docker.", "containerd.io/", "io.containerd.", "nerdctl/", "org.mobyproject.",
}

func stringSet(items ...string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func plainCompose(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("the file contains more than one YAML document; keep only one")
	}
	budget := composeMaxNodes
	return plainComposeNode(root.Content[0], 0, &budget)
}

func decodeCompose(data []byte, into any) error {
	root, err := plainCompose(data)
	if err != nil || root == nil {
		return err
	}
	return root.Decode(into)
}

func rewriteCompose(data []byte, artifact string) ([]byte, error) {
	root, err := plainCompose(data)
	if err != nil {
		return nil, composeParseError(artifact, err)
	}
	if root == nil {
		return nil, nil
	}
	out, err := yaml.Marshal(root)
	if err != nil {
		return nil, composeParseError(artifact, err)
	}
	return out, nil
}

func plainComposeNode(node *yaml.Node, depth int, budget *int) (*yaml.Node, error) {
	*budget--
	if depth > composeMaxDepth || *budget < 0 {
		return nil, errors.New("the file's anchors expand too far to be checked; write the repeated values out")
	}
	if node.Style&yaml.TaggedStyle != 0 {
		return nil, fmt.Errorf("line %d uses the YAML tag %q, which is not supported; remove it", node.Line, node.Tag)
	}
	switch node.Kind {
	case yaml.AliasNode:
		return plainComposeNode(node.Alias, depth+1, budget)
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!null":
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
		case "!!bool", "!!int", "!!float", "!!timestamp":
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: node.ShortTag(), Value: node.Value}, nil
		}
		return plainComposeString(node.Value), nil
	case yaml.SequenceNode:
		out := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, child := range node.Content {
			item, err := plainComposeNode(child, depth+1, budget)
			if err != nil {
				return nil, err
			}
			out.Content = append(out.Content, item)
		}
		return out, nil
	case yaml.MappingNode:
		return plainComposeMapping(node, depth, budget)
	}
	return nil, fmt.Errorf("line %d could not be read", node.Line)
}

func plainComposeString(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle}
}

func plainComposeMapping(node *yaml.Node, depth int, budget *int) (*yaml.Node, error) {
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	seen := map[string]bool{}
	var merges []*yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, err := plainComposeNode(node.Content[i], depth+1, budget)
		if err != nil {
			return nil, err
		}
		value, err := plainComposeNode(node.Content[i+1], depth+1, budget)
		if err != nil {
			return nil, err
		}
		if key.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("line %d uses a list or mapping as a key", node.Content[i].Line)
		}
		if seen[key.Value] {
			return nil, fmt.Errorf("line %d repeats the key %q", node.Content[i].Line, key.Value)
		}
		seen[key.Value] = true
		if key.Value != "<<" {
			out.Content = append(out.Content, plainComposeString(key.Value), value)
			continue
		}
		merges = []*yaml.Node{value}
		if value.Kind == yaml.SequenceNode {
			merges = value.Content
		}
		for _, merge := range merges {
			if merge.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("line %d merges something that is not a mapping", node.Content[i].Line)
			}
		}
	}
	for _, merge := range merges {
		for i := 0; i+1 < len(merge.Content); i += 2 {
			if key := merge.Content[i]; !seen[key.Value] {
				seen[key.Value] = true
				out.Content = append(out.Content, key, merge.Content[i+1])
			}
		}
	}
	return out, nil
}

func composeParseError(artifact string, err error) error {
	return fmt.Errorf("bubble: error: could not parse compose file %q: %w", artifact, err)
}

func parseCompose(data []byte, artifact string) (composeDoc, error) {
	var doc composeDoc
	if err := decodeCompose(data, &doc); err != nil {
		return composeDoc{}, composeParseError(artifact, err)
	}
	return doc, nil
}

func composeRefusal(artifact string, offenders []string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "bubble: error: this compose file cannot run in the sandbox (%s). Fix these before retrying:\n", artifact)
	for _, line := range offenders {
		fmt.Fprintf(&b, "  • %s\n", line)
	}
	b.WriteString("  (prefer named volumes over relative bind mounts — relative binds are VM-ephemeral)\n")
	b.WriteString("→ fix compose file and retry")
	return errors.New(b.String())
}

func hasVariable(value string) bool {
	return strings.Contains(value, "$")
}

func variableRefusal(value string) string {
	return fmt.Sprintf("%q → uses a variable, which can take its value from a .env file the sandboxed agent wrote; write the value out", value)
}

func checkComposePath(baseDir, path string, checkExists bool) string {
	switch {
	case hasVariable(path):
		return variableRefusal(path)
	case strings.ContainsAny(path, "\x00\r\n"):
		return fmt.Sprintf("%q → contains a line break", path)
	case strings.HasPrefix(path, "/"):
		return path + " → absolute path is not inside the synced workspace"
	case strings.HasPrefix(path, "~"):
		return path + " → home-relative path is not inside the synced workspace"
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." {
			return path + " → contains .., which can lead outside the project directory"
		}
	}
	abs := filepath.Join(baseDir, path)
	if !withinDir(baseDir, abs) {
		return path + " → escapes the project directory"
	}
	if checkExists {
		if _, err := os.Stat(abs); err != nil {
			return path + " → not found in the project"
		}
	}
	return ""
}

func nodeVariable(node *yaml.Node) string {
	if node.Kind == yaml.ScalarNode && hasVariable(node.Value) {
		return node.Value
	}
	for _, child := range node.Content {
		if value := nodeVariable(child); value != "" {
			return value
		}
	}
	return ""
}

func composeVolumeMount(node yaml.Node) (bindSource, problem string) {
	switch node.Kind {
	case yaml.ScalarNode:
		if hasVariable(node.Value) {
			return "", variableRefusal(node.Value)
		}
		parts := composeShortVolume.FindStringSubmatch(node.Value)
		if parts == nil {
			return "", fmt.Sprintf("%q → is not written as source:/target or source:/target:options", node.Value)
		}
		source := parts[1]
		switch {
		case len(source) == 1 && source != "." && source != "/" && source != "~":
			return "", fmt.Sprintf("%q → a one-letter source is read as a path; use a longer volume name", node.Value)
		case source == "" || composeVolumeName.MatchString(source):
			return "", ""
		case strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") || strings.HasPrefix(source, "~"):
			return source, ""
		}
		return "", fmt.Sprintf("%q → is neither a volume name nor a path starting with ./", source)
	case yaml.MappingNode:
		var m struct {
			Type   string `yaml:"type"`
			Source string `yaml:"source"`
			Target string `yaml:"target"`
		}
		if err := node.Decode(&m); err != nil {
			return "", "has an entry that could not be read"
		}
		if value := nodeVariable(&node); value != "" {
			return "", variableRefusal(value)
		}
		if !strings.HasPrefix(m.Target, "/") || strings.Contains(m.Target, ":") {
			return "", fmt.Sprintf("target %q → is not an absolute path without a colon", m.Target)
		}
		switch m.Type {
		case "tmpfs":
			return "", ""
		case "bind":
			if m.Source == "" {
				return "", "has a bind mount without a source"
			}
			if strings.Contains(m.Source, ":") {
				return "", fmt.Sprintf("%q → contains a colon, which nerdctl reads as a separator", m.Source)
			}
			return m.Source, ""
		case "volume":
			if m.Source == "" || composeVolumeName.MatchString(m.Source) {
				return "", ""
			}
			return "", fmt.Sprintf("%q → is not a volume name", m.Source)
		}
		return "", fmt.Sprintf("type %q is not supported", m.Type)
	}
	return "", "has an entry that could not be read"
}

func composeEnvFiles(node yaml.Node) ([]string, error) {
	switch node.Kind {
	case 0:
		return nil, nil
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return nil, nil
		}
		return []string{node.Value}, nil
	case yaml.SequenceNode:
		var paths []string
		for _, item := range node.Content {
			switch item.Kind {
			case yaml.ScalarNode:
				paths = append(paths, item.Value)
			case yaml.MappingNode:
				var m struct {
					Path string `yaml:"path"`
				}
				if err := item.Decode(&m); err != nil || m.Path == "" {
					return nil, errors.New("has an entry that could not be read")
				}
				paths = append(paths, m.Path)
			default:
				return nil, errors.New("has an entry that could not be read")
			}
		}
		return paths, nil
	}
	return nil, errors.New("could not be read")
}

func checkComposePort(node yaml.Node) string {
	switch node.Kind {
	case yaml.ScalarNode:
		if hasVariable(node.Value) {
			return variableRefusal(node.Value)
		}
		return ""
	case yaml.MappingNode:
		var fields map[string]yaml.Node
		if err := node.Decode(&fields); err != nil {
			return "has an entry that could not be read"
		}
		for _, key := range sortedKeys(fields) {
			if hasVariable(fields[key].Value) {
				return variableRefusal(fields[key].Value)
			}
		}
		return ""
	}
	return "has an entry that could not be read"
}

func checkComposeLogging(node yaml.Node) string {
	var logging struct {
		Driver  string               `yaml:"driver"`
		Options map[string]yaml.Node `yaml:"options"`
	}
	if err := node.Decode(&logging); err != nil {
		return "could not be read"
	}
	if logging.Driver != "" && logging.Driver != "json-file" {
		return fmt.Sprintf("driver %q is not supported; use json-file", logging.Driver)
	}
	for _, key := range sortedKeys(logging.Options) {
		if key != "max-size" && key != "max-file" {
			return fmt.Sprintf("option %q is not supported; only max-size and max-file are", key)
		}
	}
	return ""
}

func checkComposeDeploy(node yaml.Node) string {
	var deploy struct {
		Resources struct {
			Reservations struct {
				Devices yaml.Node `yaml:"devices"`
			} `yaml:"reservations"`
		} `yaml:"resources"`
	}
	if err := node.Decode(&deploy); err != nil {
		return "could not be read"
	}
	if deploy.Resources.Reservations.Devices.Kind != 0 {
		return "reserves devices, which the sandbox does not allow"
	}
	return ""
}

func checkComposeLabels(node yaml.Node) string {
	var keys []string
	switch node.Kind {
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if item.Kind != yaml.ScalarNode {
				return "has an entry that could not be read"
			}
			key, _, _ := strings.Cut(item.Value, "=")
			if hasVariable(key) {
				return variableRefusal(item.Value)
			}
			keys = append(keys, key)
		}
	case yaml.MappingNode:
		var fields map[string]yaml.Node
		if err := node.Decode(&fields); err != nil {
			return "has an entry that could not be read"
		}
		keys = sortedKeys(fields)
	case yaml.ScalarNode:
		if node.Tag != "!!null" {
			return "could not be read"
		}
	}
	for _, key := range keys {
		for _, prefix := range reservedLabelPrefixes {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(key)), prefix) {
				return fmt.Sprintf("%q is reserved for the container runtime", key)
			}
		}
	}
	return ""
}

type composeVolume struct {
	Driver   string    `yaml:"driver"`
	Labels   yaml.Node `yaml:"labels"`
	Name     string    `yaml:"name"`
	External yaml.Node `yaml:"external"`
}

func decodeComposeVolume(node yaml.Node) (composeVolume, []string, error) {
	if node.Kind == 0 || node.Tag == "!!null" {
		return composeVolume{}, nil, nil
	}
	var fields map[string]yaml.Node
	if err := node.Decode(&fields); err != nil {
		return composeVolume{}, nil, err
	}
	var volume composeVolume
	if err := node.Decode(&volume); err != nil {
		return composeVolume{}, nil, err
	}
	return volume, sortedKeys(fields), nil
}

func checkComposeVolume(node yaml.Node) string {
	volume, keys, err := decodeComposeVolume(node)
	if err != nil {
		return "could not be read"
	}
	for _, key := range keys {
		if !allowedComposeVolumeKeys[key] && !strings.HasPrefix(key, "x-") {
			return fmt.Sprintf("uses %s:, which the sandbox does not allow", key)
		}
	}
	if volume.Driver != "" && volume.Driver != "local" {
		return fmt.Sprintf("driver %q is not supported", volume.Driver)
	}
	if volume.External.Kind == yaml.MappingNode {
		return "uses the old external: {name: ...} form; write external: true and name: instead"
	}
	for _, value := range []string{volume.Name, volume.External.Value} {
		if hasVariable(value) {
			return variableRefusal(value)
		}
	}
	if external := volume.External; external.Kind != 0 && external.Value != "true" && external.Value != "false" {
		return fmt.Sprintf("external: %s is not true or false", external.Value)
	}
	if problem := checkComposeLabels(volume.Labels); problem != "" {
		return "labels " + problem
	}
	if volume.Name != "" && !composeVolumeName.MatchString(volume.Name) {
		return fmt.Sprintf("name %q is not a volume name", volume.Name)
	}
	return ""
}

func checkComposeDocument(data []byte, baseDir string, checkExists bool, artifact string) error {
	doc, err := parseCompose(data, artifact)
	if err != nil {
		return err
	}
	var raw struct {
		Top      map[string]yaml.Node            `yaml:",inline"`
		Services map[string]map[string]yaml.Node `yaml:"services"`
	}
	if err := decodeCompose(data, &raw); err != nil {
		return composeParseError(artifact, err)
	}

	var offenders []string
	for _, key := range sortedKeys(raw.Top) {
		if !allowedComposeKeys[key] && !strings.HasPrefix(key, "x-") {
			offenders = append(offenders, fmt.Sprintf("top-level %s: is not allowed in the sandbox", key))
		}
	}
	if len(doc.Services) == 0 {
		offenders = append(offenders, "the file declares no services")
	}
	for _, name := range sortedKeys(doc.Services) {
		svc := doc.Services[name]
		report := func(field, detail string) {
			if detail != "" {
				offenders = append(offenders, fmt.Sprintf("service %q %s %s", name, field, detail))
			}
		}
		for _, key := range sortedKeys(raw.Services[name]) {
			switch {
			case key == "build":
				report("uses build:", "(unsupported — image-based services only)")
			case !allowedComposeServiceKeys[key] && !strings.HasPrefix(key, "x-"):
				report("uses "+key+":,", "which the sandbox does not allow")
			}
		}
		for _, volume := range svc.Volumes {
			source, problem := composeVolumeMount(volume)
			if source != "" {
				problem = checkComposePath(baseDir, source, checkExists)
			}
			report("volumes", problem)
		}
		envFiles, err := composeEnvFiles(svc.EnvFile)
		if err != nil {
			report("env_file", err.Error())
		}
		for _, path := range envFiles {
			report("env_file", checkComposePath(baseDir, path, checkExists))
		}
		for _, port := range svc.Ports {
			report("ports", checkComposePort(port))
		}
		if logging, ok := raw.Services[name]["logging"]; ok {
			report("logging", checkComposeLogging(logging))
		}
		if labels, ok := raw.Services[name]["labels"]; ok {
			report("labels", checkComposeLabels(labels))
		}
		if deploy, ok := raw.Services[name]["deploy"]; ok {
			report("deploy", checkComposeDeploy(deploy))
		}
	}
	for _, name := range sortedKeys(doc.Volumes) {
		if !composeVolumeName.MatchString(name) {
			offenders = append(offenders, fmt.Sprintf("volume %q → use a name with at least two letters, digits, dots, dashes or underscores", name))
		}
		if problem := checkComposeVolume(doc.Volumes[name]); problem != "" {
			offenders = append(offenders, fmt.Sprintf("volume %q %s", name, problem))
		}
	}
	if len(offenders) > 0 {
		return composeRefusal(artifact, offenders)
	}
	return nil
}

func composeWorkspacePaths(doc composeDoc) (binds, envs []string) {
	bindPaths, envPaths := map[string]bool{}, map[string]bool{".env": true}
	for _, svc := range doc.Services {
		for _, volume := range svc.Volumes {
			if source, _ := composeVolumeMount(volume); source != "" {
				bindPaths[source] = true
			}
		}
		envFiles, _ := composeEnvFiles(svc.EnvFile)
		for _, path := range envFiles {
			envPaths[path] = true
		}
	}
	return sortedKeys(bindPaths), sortedKeys(envPaths)
}
