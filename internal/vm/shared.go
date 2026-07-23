package vm

import "bubble/internal/config"

func sharedMode(vmName string, cfg config.Config) bool {
	return vmName != cfg.Name
}

func imageTagFor(vmName string, cfg config.Config) string {
	if sharedMode(vmName, cfg) {
		return cfg.Name
	}
	return "bubble-agent"
}

func workspaceRelPathFor(vmName string, cfg config.Config) string {
	if sharedMode(vmName, cfg) {
		return config.VMWorkspaceDir + "/" + cfg.Name
	}
	return config.VMWorkspaceDir
}
