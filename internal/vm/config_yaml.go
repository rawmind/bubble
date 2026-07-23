package vm

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

type limaContainerd struct {
	System bool `yaml:"system"`
	User   bool `yaml:"user"`
}

type limaProvisionEntry struct {
	Mode   string `yaml:"mode"`
	Script string `yaml:"script"`
}

type limaProbeEntry struct {
	Mode        string `yaml:"mode"`
	Description string `yaml:"description,omitempty"`
	Script      string `yaml:"script"`
	Hint        string `yaml:"hint,omitempty"`
}

type limaMountEntry struct {
	Location string `yaml:"location"`
	Writable bool   `yaml:"writable"`
}

type limaConfig struct {
	Base       []string             `yaml:"base,omitempty"`
	CPUs       int                  `yaml:"cpus"`
	Memory     string               `yaml:"memory"`
	Disk       string               `yaml:"disk,omitempty"`
	Containerd limaContainerd       `yaml:"containerd"`
	Provision  []limaProvisionEntry `yaml:"provision"`
	Probes     []limaProbeEntry     `yaml:"probes"`
	Mounts     []limaMountEntry     `yaml:"mounts"`
}

func memoryMiBString(memGiB float64) string {
	memBytes := int64(memGiB * 1024 * 1024 * 1024)
	memMiB := memBytes / 1048576
	if memMiB < 1 {
		memMiB = 1
	}
	return fmt.Sprintf("%dMiB", memMiB)
}

const defaultDiskSize = "20GiB"
const sharedDiskSize = "60GiB"

func buildLimaConfig(cpus int, memGiB float64, provisionScript string, absProjectPath string, outputDir string, shared bool) ([]byte, error) {
	memoryStr := memoryMiBString(memGiB)

	disk := defaultDiskSize
	mounts := []limaMountEntry{
		{Location: absProjectPath, Writable: false},
		{Location: outputDir, Writable: true},
	}
	if shared {
		disk = sharedDiskSize
		mounts = []limaMountEntry{
			{Location: outputDir, Writable: true},
		}
	}

	cfg := limaConfig{

		Base:   []string{"template:_images/ubuntu"},
		CPUs:   cpus,
		Disk:   disk,
		Memory: memoryStr,
		Containerd: limaContainerd{
			System: true,
			User:   false,
		},
		Provision: []limaProvisionEntry{
			{Mode: "system", Script: provisionScript},
		},
		Probes: []limaProbeEntry{
			{
				Mode:        "readiness",
				Description: "bubble first-run provisioning (gVisor install + CNI loopback patch) to finish",
				Script:      probeScript,
				Hint:        "Provisioning did not finish in time — inspect with `limactl shell <name> -- cat /var/log/cloud-init-output.log`",
			},
		},
		Mounts: mounts,
	}

	out, err := yaml.Marshal(&cfg)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not marshal Lima instance config: %w", err)
	}
	return out, nil
}
