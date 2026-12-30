package network

import (
	"os/exec"
	"strconv"
)

type fakeVM struct {
	run  func(args ...string) ([]byte, error)
	copy func(hostPath, vmPath string) ([]byte, error)
}

func (f *fakeVM) Run(args ...string) ([]byte, error)       { return f.run(args...) }
func (f *fakeVM) Ask(args ...string) ([]byte, error)       { return f.run(args...) }
func (f *fakeVM) AskOutput(args ...string) ([]byte, error) { return f.run(args...) }
func (f *fakeVM) Read(args ...string) ([]byte, error)      { return f.run(args...) }

func (f *fakeVM) Copy(hostPath, vmPath string) ([]byte, error) { return f.copy(hostPath, vmPath) }

func fakeExitError(code int) error {
	return exec.Command("sh", "-c", "exit "+strconv.Itoa(code)).Run()
}
