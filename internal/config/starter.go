package config

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

// starter is the file WriteStarter writes: one local Ollama provider and the
// two agents Ellie needs, with the optional settings commented out.
//
//go:embed starter.yaml
var starter []byte

// StarterModelEnv is the environment variable the starter file reads the
// model name from.
const StarterModelEnv = "ELLIE_MODEL"

// WriteStarter writes a starter configuration to path, creating its
// directory if needed. It never replaces a file: if one is already at path,
// it returns an error that matches fs.ErrExist.
func WriteStarter(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	// O_EXCL makes the check and the create one step, so two gateways
	// starting together cannot both write.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	_, err = f.Write(starter)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("config: write %s: %w", path, err)
	}
	return nil
}
