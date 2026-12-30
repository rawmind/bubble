package network

type VM interface {
	Run(args ...string) ([]byte, error)
	Ask(args ...string) ([]byte, error)
	AskOutput(args ...string) ([]byte, error)
	Read(args ...string) ([]byte, error)
	Copy(hostPath, vmPath string) ([]byte, error)
}
