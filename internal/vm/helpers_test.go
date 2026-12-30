package vm

import (
	"bubble/internal/config"
	"bubble/internal/export/exporttest"
)

var (
	captureOutput         = exporttest.CaptureOutput
	runGit                = exporttest.Git
	skipIfNoGit           = exporttest.SkipIfNoGit
	initGitRepo           = exporttest.InitGitRepo
	realTestDir           = exporttest.RealDir
	writeRecordTestFile   = exporttest.WriteFile
	hostRepoForRecordTest = exporttest.HostRepo
	readFile              = exporttest.ReadFile
)

func copyRecordKey(added string) string { return config.CopyRecordKey(added) }

func copyRecordDir(cfg config.Config, key string) string { return cfg.CopyRecordDir(key) }

const unpatchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge"},{"type":"portmap"}]}`
const patchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge"},{"type":"portmap"},{"type":"loopback"}]}`
