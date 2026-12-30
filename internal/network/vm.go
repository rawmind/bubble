// Package network sets up the networks of a sandbox inside its VM: the network a compose stack
// shares with the sandbox, and the one that limits a sandbox to its allowed sites and logs what it asked for.
package network

// VM runs commands in the VM that holds the sandbox.
type VM interface {
	// Run may take minutes and returns stdout and stderr together, like Ask.
	Run(args ...string) ([]byte, error)
	// Ask is for quick questions: it fails early if the VM does not answer.
	Ask(args ...string) ([]byte, error)
	// AskOutput is Ask without stderr, for answers that are parsed.
	AskOutput(args ...string) ([]byte, error)
	// Read is Run without stderr, for files that are parsed.
	Read(args ...string) ([]byte, error)
	// Copy copies a file from the host to a path in the VM.
	Copy(hostPath, vmPath string) ([]byte, error)
}
