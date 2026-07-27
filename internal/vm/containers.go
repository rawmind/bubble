package vm

import (
	"encoding/json"
	"strings"

	"bubble/internal/subprocess"
)

type ContainerRow struct {
	Project string
	Service string
	Session string
	Name    string
	Image   string
	Status  string
	Ports   string
}

type psRow struct {
	Names  string `json:"Names"`
	Image  string `json:"Image"`
	Status string `json:"Status"`
	Ports  string `json:"Ports"`
	Labels string `json:"Labels"`
}

func labelValue(labels, key string) string {
	prefix := key + "="
	for _, kv := range strings.Split(labels, ",") {
		kv = strings.TrimSpace(kv)
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix)
		}
	}
	return ""
}

func ListBubbleContainers(vmName string) ([]ContainerRow, error) {
	out, err := runShellExec(vmName, "sudo", "nerdctl", "ps", "--format", "{{json .}}")
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to list containers", out, err)
	}

	var rows []ContainerRow
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r psRow
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		project := composeProjectFromLabels(r.Labels)
		session := labelValue(r.Labels, "bubble.session")
		if !strings.HasPrefix(project, "bubble-") && session == "" {
			continue
		}
		rows = append(rows, ContainerRow{
			Project: project,
			Service: labelValue(r.Labels, "com.docker.compose.service"),
			Session: session,
			Name:    r.Names,
			Image:   r.Image,
			Status:  r.Status,
			Ports:   r.Ports,
		})
	}
	return rows, nil
}
