package config

import (
	"encoding/json"
	"fmt"
	"os"
)

const (
	BindingModeShared     = "shared"
	BindingModePerProject = "per-project"
)

type Binding struct {
	VM   string `json:"vm"`
	Mode string `json:"mode"`
}

func WriteBinding(c Config, b Binding) error {
	if err := os.MkdirAll(c.SandboxDir, 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not create sandbox dir for binding: %w", err)
	}
	data, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("bubble: error: could not encode binding: %w", err)
	}
	if err := os.WriteFile(c.BindingFilePath(), data, 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not write binding: %w", err)
	}
	return nil
}

func ReadBinding(c Config) (Binding, bool, error) {
	data, err := os.ReadFile(c.BindingFilePath())
	if err != nil {
		if os.IsNotExist(err) {
			return Binding{}, false, nil
		}
		return Binding{}, false, fmt.Errorf("bubble: error: could not read binding: %w", err)
	}
	var b Binding
	if err := json.Unmarshal(data, &b); err != nil {
		return Binding{}, false, fmt.Errorf("bubble: error: could not parse binding: %w", err)
	}
	return b, true, nil
}
