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

// limaMountEntry is a single Lima `mounts:` block entry. bubble always
// declares its mounts explicitly (D-02) — it never relies on
// `template:default`'s own inherited mounts, since projects are not
// guaranteed to live under $HOME.
type limaMountEntry struct {
	Location string `yaml:"location"`
	Writable bool   `yaml:"writable"`
}

// limaConfig is the (deliberately minimal) subset of Lima's instance
// config schema bubble needs. buildLimaConfig declares exactly one
// always-present, read-only mount — the project directory (D-01/D-02) —
// plus, as of this phase (04-01), a second, deliberately narrow writable
// mount for `bubble export`'s output directory (D-02's one exception; see
// limaMountEntry). ~/.claude and ~/.cursor are no longer host-mounted at
// all as of this plan's VM-native credential architecture: they are
// created once by provisioning (internal/vm/provision/setup.sh) and
// bind-mounted read-write from fixed VM-local paths by
// internal/vm/shell.go's buildContainerRunArgs, never derived from any
// host path.
type limaConfig struct {
	Base       []string             `yaml:"base,omitempty"` // e.g. ["template:_images/ubuntu"] — the OS image manifest only, deliberately never "template:default" (see buildLimaConfig's own doc comment)
	CPUs       int                  `yaml:"cpus"`
	Memory     string               `yaml:"memory"` // e.g. "29491MiB" — always a whole-MiB integer so the parsed byte count is guaranteed an exact multiple of 1 MiB, which Apple's Virtualization.framework requires (VZErrorDomain Code=2 otherwise — see 02-UAT.md gaps G-02-1/G-02-2)
	Disk       string               `yaml:"disk,omitempty"`
	Containerd limaContainerd       `yaml:"containerd"`
	Provision  []limaProvisionEntry `yaml:"provision"`
	Probes     []limaProbeEntry     `yaml:"probes"`
	Mounts     []limaMountEntry     `yaml:"mounts"`
}

// memoryMiBString converts memGiB to a whole-MiB "<N>MiB" string. It floors
// the byte count (via truncating int64 conversion, matching sandboxResources'
// documented truncation semantics) down to the nearest whole MiB *after*
// converting to bytes — not by multiplying memGiB by 1024 directly — which is
// what guarantees the returned value's byte count is an exact multiple of
// 1048576 (1 MiB). Apple's Virtualization.framework (Lima's macOS `vz`
// driver) rejects non-exact Memory values outright with VZErrorDomain
// Code=2, which is why the previous lossy 1-decimal GiB string format broke
// `bubble shell` (02-UAT.md gaps G-02-1/G-02-2). The result is clamped to a
// minimum of 1 MiB even for a degenerate near-zero memGiB input.
func memoryMiBString(memGiB float64) string {
	memBytes := int64(memGiB * 1024 * 1024 * 1024)
	memMiB := memBytes / 1048576
	if memMiB < 1 {
		memMiB = 1
	}
	return fmt.Sprintf("%dMiB", memMiB)
}

func buildLimaConfig(cpus int, memGiB float64, provisionScript string, absProjectPath string, outputDir string) ([]byte, error) {
	memoryStr := memoryMiBString(memGiB)
	cfg := limaConfig{
		// "template:_images/ubuntu", never "template:default": Lima's
		// "template:default" is itself base:-composed from
		// "template:_images/ubuntu" (the OS image manifest) PLUS
		// "template:_default/mounts" (an implicit, unwritable "~" mount).
		// Lima merges base: templates by concatenating list fields, so
		// pulling in "template:default" for its images also silently drags
		// in that "~" mount — which sits as a read-only ancestor directly
		// above the writable outputDir mount below (outputDir always lives
		// under the user's home directory). A writable mount nested under a
		// read-only parent is unreliable with vz+virtiofs on macOS (Lima
		// reports the mount as "rw" but writes fail with "Read-only file
		// system" — https://github.com/lima-vm/lima/issues/873,
		// https://github.com/lima-vm/lima/issues/2437; discovered live
		// during this phase's 04-03 human-verify checkpoint). Depending on
		// the narrower "template:_images/ubuntu" fragment gets the identical
		// image manifest with zero inherited mounts, so this file's own two
		// explicit Mounts entries below are the only mounts Lima ever
		// applies — finally fully realizing D-01/D-02's original intent
		// ("never relies on template:default's inherited mounts").
		Base:   []string{"template:_images/ubuntu"},
		CPUs:   cpus,
		Disk:   "20GiB",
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
		Mounts: []limaMountEntry{
			{Location: absProjectPath, Writable: false},
			{Location: outputDir, Writable: true},
		},
	}

	out, err := yaml.Marshal(&cfg)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not marshal Lima instance config: %w", err)
	}
	return out, nil
}
