package vm

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// limaContainerd controls Lima's containerd.system/user fields. bubble
// enables only the rootful (system) containerd gVisor is provisioned
// against, and explicitly disables the rootless (user) one Lima's
// template:default would otherwise start alongside it (Pitfall 5) — so
// gVisor's rootful containerd is the only containerd Lima manages.
type limaContainerd struct {
	System bool `yaml:"system"`
	User   bool `yaml:"user"`
}

// limaProvisionEntry is a single Lima `provision:` block entry.
type limaProvisionEntry struct {
	Mode   string `yaml:"mode"` // "system" for this phase's gVisor/CNI script
	Script string `yaml:"script"`
}

// limaProbeEntry is a single Lima `probes:` block entry — a readiness gate
// checked before `limactl start` is considered successful (Open Question
// 3), closing the create/provision race.
type limaProbeEntry struct {
	Mode        string `yaml:"mode"` // "readiness" — the only supported mode
	Description string `yaml:"description,omitempty"`
	Script      string `yaml:"script"`
	Hint        string `yaml:"hint,omitempty"`
}

// limaConfig is the (deliberately minimal) subset of Lima's instance
// config schema bubble needs. No mounts field is included — project
// rsync/mounting is out of scope for this phase, deferred to Phase 3.
type limaConfig struct {
	Base       []string             `yaml:"base,omitempty"` // e.g. ["template:default"] to inherit images/mounts/etc.
	CPUs       int                  `yaml:"cpus"`
	Memory     string               `yaml:"memory"` // e.g. "28.8GiB" — Lima accepts a string with a unit suffix
	Containerd limaContainerd       `yaml:"containerd"`
	Provision  []limaProvisionEntry `yaml:"provision"`
	Probes     []limaProbeEntry     `yaml:"probes"`
}

// buildLimaConfig assembles the full Lima instance config piped to
// `limactl create -y --name=<name> -` (Pattern 2). It is built via typed
// yaml.v3 struct marshaling (never string concatenation/fmt.Sprintf into a
// raw YAML document, T-02-04) so no field can inject YAML structure.
func buildLimaConfig(cpus int, memGiB float64, provisionScript string) ([]byte, error) {
	cfg := limaConfig{
		Base:   []string{"template:default"},
		CPUs:   cpus,
		Memory: fmt.Sprintf("%.1fGiB", memGiB),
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
	}

	out, err := yaml.Marshal(&cfg)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not marshal Lima instance config: %w", err)
	}
	return out, nil
}
