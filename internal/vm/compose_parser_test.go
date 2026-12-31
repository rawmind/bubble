package vm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

type composeParserCase struct {
	ID      int    `json:"id"`
	Compose string `json:"compose"`
}

type composeParserVerdict struct {
	ID       int      `json:"id"`
	Refusal  string   `json:"refusal,omitempty"`
	Compose  string   `json:"compose,omitempty"`
	Override string   `json:"override,omitempty"`
	Paths    []string `json:"paths,omitempty"`
}

func judgeComposeCase(c composeParserCase) (verdict composeParserVerdict) {
	verdict.ID = c.ID
	defer func() {
		if r := recover(); r != nil {
			verdict = composeParserVerdict{ID: c.ID, Refusal: fmt.Sprintf("panic: %v", r)}
		}
	}()
	refuse := func(err error) composeParserVerdict {
		return composeParserVerdict{ID: c.ID, Refusal: err.Error()}
	}
	staged, err := rewriteCompose([]byte(c.Compose), "compose.yaml")
	if err != nil {
		return refuse(err)
	}
	if err := checkComposeDocument(staged, "/workspace", false, "compose.yaml"); err != nil {
		return refuse(err)
	}
	doc, err := parseCompose(staged, "compose.yaml")
	if err != nil {
		return refuse(err)
	}
	override, err := composeOverride(doc, "bubble-net")
	if err != nil {
		return refuse(err)
	}
	binds, envs := composeWorkspacePaths(doc)
	paths := safeComposePaths{Binds: map[string]string{}, Envs: map[string]string{}}
	for i, path := range binds {
		paths.Binds[path] = fmt.Sprintf("/pins/%d", i)
		verdict.Paths = append(verdict.Paths, paths.Binds[path])
	}
	for _, path := range envs {
		paths.Envs[path] = path
		verdict.Paths = append(verdict.Paths, path)
	}
	if staged, err = useSafeComposePaths(staged, paths, "compose.yaml"); err != nil {
		return refuse(err)
	}
	verdict.Compose = string(staged)
	verdict.Override = string(override)
	return verdict
}

func TestComposeParserCases(t *testing.T) {
	dir := os.Getenv("BUBBLE_COMPOSE_CASES")
	if dir == "" {
		t.Skip("run tests/composeparser/run.sh")
	}
	data, err := os.ReadFile(filepath.Join(dir, "cases.json"))
	require.NoError(t, err)
	var cases []composeParserCase
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases)
	verdicts := make([]composeParserVerdict, 0, len(cases))
	for _, c := range cases {
		verdict := judgeComposeCase(c)
		require.NotRegexp(t, "^panic: ", verdict.Refusal, "case %d:\n%s", c.ID, c.Compose)
		verdicts = append(verdicts, verdict)
	}
	out, err := json.Marshal(verdicts)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "verdicts.json"), out, 0o600))
}
