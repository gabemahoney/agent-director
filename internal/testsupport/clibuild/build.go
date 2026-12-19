// Package clibuild shares the actual CLI build used by subprocess test fixtures.
package clibuild

import (
	"fmt"
	"os/exec"

	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
)

func Build(path string) error {
	sandboxguard.Require()
	command := exec.Command("go", "build", "-o", path, "github.com/gabemahoney/agent-director/cmd/agent-director")
	// Match release adapters: Linux must not run a dynamic loader before main.
	// The last entry wins without changing the parent test's environment.
	command.Env = append(command.Environ(), "CGO_ENABLED=0")
	out, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build CLI: %w\n%s", err, out)
	}
	return nil
}
