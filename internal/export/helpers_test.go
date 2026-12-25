package export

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
