package vm

import "bubble/internal/config"

func copyRecordKey(added string) string { return config.CopyRecordKey(added) }

func copyRecordDir(cfg config.Config, key string) string { return cfg.CopyRecordDir(key) }
