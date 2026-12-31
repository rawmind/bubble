package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	composecli "github.com/compose-spec/compose-go/v2/cli"
	compose "github.com/compose-spec/compose-go/v2/types"
	"github.com/containerd/nerdctl/v2/cmd/nerdctl/container"
	"github.com/containerd/nerdctl/v2/pkg/composer/serviceparser"
	"github.com/containerd/nerdctl/v2/pkg/inspecttypes/native"
	"github.com/containerd/nerdctl/v2/pkg/mountutil"
	"github.com/containerd/nerdctl/v2/pkg/mountutil/volumestore"
	"github.com/containerd/nerdctl/v2/pkg/referenceutil"
	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"
)

const (
	projectName    = "bubble-case"
	sessionNetwork = "bubble-net"
)

var allowedFlags = []string{
	"add-host", "cap-drop", "cgroup-parent", "cidfile", "cpu-shares", "cpus", "cpuset-cpus", "detach", "dns", "dns-option", "dns-search", "entrypoint", "env",
	"health-cmd", "health-interval", "health-retries", "health-start-interval", "health-start-period", "health-timeout", "hostname", "init",
	"interactive", "ip", "label", "log-driver", "log-opt", "mac-address", "memory", "name", "net", "no-healthcheck", "pids-limit", "platform",
	"publish", "pull", "read-only", "restart", "runtime", "security-opt", "shm-size", "stop-signal", "stop-timeout", "tmpfs", "tty", "ulimit",
	"user", "volume", "workdir",
}

var reservedLabels = []string{"bubble.", "com.docker.", "containerd.io/", "io.containerd.", "nerdctl/", "org.mobyproject."}

type verdict struct {
	ID       int      `json:"id"`
	Refusal  string   `json:"refusal"`
	Compose  string   `json:"compose"`
	Override string   `json:"override"`
	Paths    []string `json:"paths"`
}

type outcome struct {
	rejected   string
	containers int
	problems   []string
}

type volumes struct {
	volumestore.VolumeStore
}

func (volumes) CreateWithoutLock(name string, _ []string) (*native.Volume, error) {
	return &native.Volume{Name: name, Mountpoint: "/volumes/" + name}, nil
}

type bubbleView struct {
	Services map[string]struct {
		Image string `yaml:"image"`
	} `yaml:"services"`
	Volumes map[string]*struct {
		Name string `yaml:"name"`
	} `yaml:"volumes"`
}

func load(workspace string, files []string) (*compose.Project, error) {
	options, err := composecli.NewProjectOptions(files,
		composecli.WithOsEnv,
		composecli.WithWorkingDirectory(workspace),
		composecli.WithConfigFileEnv,
		composecli.WithDefaultConfigPath,
		composecli.WithEnvFiles(),
		composecli.WithDotEnv,
		composecli.WithName(projectName),
		composecli.WithProfiles(nil),
	)
	if err != nil {
		return nil, err
	}
	return options.LoadProject(context.Background())
}

func judge(workspace, stage, env string, v verdict) (result outcome) {
	defer func() {
		if r := recover(); r != nil {
			result.problems = append(result.problems, fmt.Sprintf("nerdctl's parser panicked: %v", r))
		}
	}()
	report := func(format string, args ...any) {
		result.problems = append(result.problems, fmt.Sprintf(format, args...))
	}
	files := []string{filepath.Join(stage, "compose.yaml"), filepath.Join(stage, "override.yaml")}
	for path, data := range map[string]string{files[0]: v.Compose, files[1]: v.Override, filepath.Join(workspace, ".env"): env} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			panic(err)
		}
	}
	project, err := load(workspace, files)
	if err != nil {
		result.rejected = "load: " + err.Error()
		return result
	}
	var view bubbleView
	if err := yaml.Unmarshal([]byte(v.Compose), &view); err != nil {
		report("bubble's parser cannot read the staged file: %v", err)
		return result
	}
	checked := map[string]bool{}
	for _, path := range v.Paths {
		if slices.Contains(strings.Split(path, "/"), "..") {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(workspace, path)
		}
		checked[path] = true
	}

	if project.Name != projectName {
		report("project name is %q", project.Name)
	}
	if len(project.ComposeFiles) != 2 {
		report("loads these files: %v", project.ComposeFiles)
	}
	if len(project.Secrets) > 0 || len(project.Configs) > 0 {
		report("has secrets or configs")
	}
	for key, network := range project.Networks {
		external := bool(network.External) && network.Name == sessionNetwork
		own := !bool(network.External) && key == "default" && network.Name == projectName+"_default" && network.Driver == "" && len(network.DriverOpts) == 0
		if !external && !own {
			report("network %q is %q (external %v, driver %q)", key, network.Name, network.External, network.Driver)
		}
	}
	volumeNames := map[string]bool{}
	for key, volume := range project.Volumes {
		volumeNames[volume.Name] = true
		seen, declared := view.Volumes[key]
		want := []string{projectName + "_" + key}
		if bool(volume.External) {
			want = append(want, key)
		}
		if seen != nil && seen.Name != "" {
			want = []string{seen.Name}
		}
		if !declared || !slices.Contains(want, volume.Name) {
			report("volume %q is %q, which bubble did not see", key, volume.Name)
		}
		if (volume.Driver != "" && volume.Driver != "local") || len(volume.DriverOpts) > 0 {
			report("volume %q uses driver %q with options %v", key, volume.Driver, volume.DriverOpts)
		}
		for label := range volume.Labels {
			checkLabel(report, fmt.Sprintf("volume %q", key), label)
		}
	}

	all := compose.Services{}
	for name, service := range project.Services {
		all[name] = service
	}
	for name, service := range project.DisabledServices {
		all[name] = service
	}
	for name := range view.Services {
		if _, ok := all[name]; !ok {
			report("nerdctl does not see service %q", name)
		}
	}
	names := make([]string, 0, len(all))
	for name := range all {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		service := all[name]
		seen, ok := view.Services[name]
		if !ok {
			report("bubble does not see service %q", name)
		}
		if !strings.Contains(seen.Image, "$") && seen.Image != service.Image {
			report("service %q uses image %q, bubble saw %q", name, service.Image, seen.Image)
		}
		for _, file := range service.EnvFiles {
			if !checked[filepath.Clean(file.Path)] {
				report("service %q reads env_file %q, which bubble did not check", name, file.Path)
			}
		}
		parsed, err := serviceparser.Parse(project, service)
		if err != nil {
			result.rejected = "service: " + err.Error()
			continue
		}
		if _, err := referenceutil.Parse(parsed.Image); err != nil {
			result.rejected = "image: " + err.Error()
			continue
		}
		for _, c := range parsed.Containers {
			for _, dir := range c.Mkdir {
				if !checked[filepath.Clean(dir)] {
					report("service %q creates directory %q, which bubble did not check", name, dir)
				}
			}
			if err := checkRun(func(format string, args ...any) {
				report("service %q "+format, append([]any{name}, args...)...)
			}, c.RunArgs, parsed.Image, service.Command, volumeNames, checked); err != nil {
				result.rejected = "run: " + err.Error()
				continue
			}
			result.containers++
		}
	}
	return result
}

func checkLabel(report func(string, ...any), owner, label string) {
	key := strings.ToLower(strings.TrimSpace(label))
	for _, prefix := range reservedLabels {
		if strings.HasPrefix(key, prefix) {
			report("%s sets the reserved label %q", owner, label)
		}
	}
}

func checkRun(report func(string, ...any), args []string, image string, command, volumeNames any, checked map[string]bool) error {
	names := volumeNames.(map[string]bool)
	run := container.RunCommand()
	if err := run.ParseFlags(args); err != nil {
		return err
	}
	flags := run.Flags()
	want := append([]string{image}, command.(compose.ShellCommand)...)
	if !slices.Equal(flags.Args(), want) {
		report("runs %q instead of %q", flags.Args(), want)
	}
	flags.Visit(func(flag *pflag.Flag) {
		if !slices.Contains(allowedFlags, flag.Name) {
			report("sets --%s=%s", flag.Name, flag.Value)
		}
	})
	if runtime, _ := flags.GetString("runtime"); runtime != "runsc" {
		report("runs with runtime %q", runtime)
	}
	if options, _ := flags.GetStringArray("security-opt"); !slices.Equal(options, []string{"no-new-privileges"}) {
		report("runs with security options %q", options)
	}
	if parent, _ := flags.GetString("cgroup-parent"); parent != "" && parent != "bubble.slice" {
		report("runs in the cgroup %q", parent)
	}
	networks, _ := flags.GetStringSlice("net")
	for _, network := range networks {
		if network != sessionNetwork && network != projectName+"_default" {
			report("joins network %q", network)
		}
	}
	labels, _ := flags.GetStringArray("label")
	for _, label := range labels {
		key, _, _ := strings.Cut(label, "=")
		checkLabel(report, "", key)
	}
	if driver, _ := flags.GetString("log-driver"); driver != "json-file" {
		report("logs with driver %q", driver)
	}
	logOptions, _ := flags.GetStringArray("log-opt")
	for _, option := range logOptions {
		if key, _, _ := strings.Cut(option, "="); key != "max-size" && key != "max-file" {
			report("sets log option %q", option)
		}
	}
	mounts, _ := flags.GetStringArray("volume")
	var rejected error
	for _, mount := range mounts {
		processed, err := mountutil.ProcessFlagV(mount, volumes{}, false, "runsc")
		switch {
		case err != nil:
			rejected = errors.Join(rejected, fmt.Errorf("mount %q: %w", mount, err))
		case processed.Type == mountutil.Bind && !checked[processed.Mount.Source]:
			report("mounts %q from %q, which bubble did not check", mount, processed.Mount.Source)
		case processed.Type == mountutil.Volume && processed.Name != "" && !names[processed.Name]:
			report("mounts undeclared volume %q", processed.Name)
		case processed.Type != mountutil.Bind && processed.Type != mountutil.Volume:
			report("mounts %q as %q", mount, processed.Type)
		}
	}
	return rejected
}
