package vm

import "bubble/internal/config"

const SharedVMName = config.SharedVMName

func imageTagFor(vmName string, cfg config.Config) string {
	if cfg.IsShared(vmName) {
		return cfg.Name
	}
	return "bubble-agent"
}

func baseImageTagFor(vmName string, cfg config.Config) string {
	return imageTagFor(vmName, cfg) + "-base"
}

func workspaceRelPathFor(vmName string, cfg config.Config) string {
	if cfg.IsShared(vmName) {
		return config.VMWorkspaceDir + "/" + cfg.Name
	}
	return config.VMWorkspaceDir
}
