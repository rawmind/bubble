package vm

import "bubble/internal/config"

const SharedVMName = "bubble-shared"

func sharedMode(vmName string, cfg config.Config) bool {
	return vmName != cfg.Name
}

func imageTagFor(vmName string, cfg config.Config) string {
	if sharedMode(vmName, cfg) {
		return cfg.Name
	}
	return "bubble-agent"
}

// Names stage 1 of the two-stage `-f` build: the user's Dockerfile built raw
// and run-contract-probed, before any preset layer (D-14).
// Deterministic sibling of imageTagFor — one naming rule per resource, defined
// once, so the two can never desynchronize.
//
// It is overwritten each build and never explicitly removed. That is deliberate
// (D-17): there is no cleanup code because cleanup is where prune-ordering bugs
// live, and a failed stage 2 leaves the probed, contract-verified stage-1 image
// inspectable under a predictable name.
func baseImageTagFor(vmName string, cfg config.Config) string {
	return imageTagFor(vmName, cfg) + "-base"
}

// Names where a preset's credential path lives inside the VM, given the
// preset's home-relative mount path. Fourth sibling of the naming rules above:
// sharedMode guard first, one rule per resource, no branching beyond it.
//
// In the shared VM each project gets its own subtree so two projects selecting
// the same preset can never see each other's agent credentials (D-20, T-19-08).
// The container-side path is deliberately NOT namespaced — that is the whole
// point of the MountSet VMPath/ContainerEntry.Path split.
//
// Per-project mode returns exactly the path a per-project sandbox already had,
// so existing credential state stays valid and nothing migrates (D-22).
//
// The prefix is the fixed "/home/<run-user>" literal rather than a
// guest-home-relative path resolved at call time the way workspaceRelPathFor's
// callers do it. ensureCredentialPaths has never made an `echo $HOME` round
// trip and it runs on every shell launch; a home-relative shape would put a VM
// call on that hot path and make plan 19-03's host-side containment check
// depend on a value only the VM can supply. Recorded in 19-05's SUMMARY as a
// deliberate divergence from workspaceRelPathFor's convention.
func presetVMPathFor(vmName string, cfg config.Config, rel string) string {
	if sharedMode(vmName, cfg) {
		return "/home/" + cfg.ContainerdUser + "/credentials/" + cfg.Name + "/" + rel
	}
	return "/home/" + cfg.ContainerdUser + "/" + rel
}

func workspaceRelPathFor(vmName string, cfg config.Config) string {
	if sharedMode(vmName, cfg) {
		return config.VMWorkspaceDir + "/" + cfg.Name
	}
	return config.VMWorkspaceDir
}
