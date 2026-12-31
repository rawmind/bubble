package workspace

import (
	"errors"
	"fmt"
	"os"
)

func ExistingFile(name string) (string, error) {
	file, err := filePath(name)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
		return "", missing(name, file)
	}
	info, err := os.Stat(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("bubble: error: workspace %s (%q) is a link to a file that does not exist; repair or remove the link", name, file)
	case err != nil:
		return "", fmt.Errorf("bubble: error: cannot read workspace %s (%q): %w", name, file, err)
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("bubble: error: workspace %s (%q) is not a regular file", name, file)
	}
	return file, nil
}
