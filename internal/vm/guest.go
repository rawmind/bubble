package vm

// Guest names a VM and runs commands in it for other packages.
type Guest string

func (g Guest) Run(args ...string) ([]byte, error)  { return runShellExec(string(g), args...) }
func (g Guest) Ask(args ...string) ([]byte, error)  { return queryVM(string(g), args...) }
func (g Guest) Read(args ...string) ([]byte, error) { return readFromVM(string(g), args...) }

func (g Guest) AskOutput(args ...string) ([]byte, error) { return answerFromVM(string(g), args...) }

func (g Guest) Copy(hostPath, vmPath string) ([]byte, error) {
	return runCopy(hostPath, string(g)+":"+vmPath)
}
