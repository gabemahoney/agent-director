package launchenv_test

import (
	"debug/elf"
	"debug/macho"
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/testsupport/clibuild"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

// b.xdb/R3-2: inspect actual built-image metadata, never execute the hostile
// image. Darwin controls check capture gating only, not native loader safety.
func TestCaptureAdapterStartupImages(t *testing.T) {
	// Serial: owns the process-wide adapter override.
	variants := clibuild.StartupImages(t)
	if runtime.GOOS == "linux" {
		for _, image := range variants {
			if image.Kind != "built adapter" && image.Kind != "PT_INTERP" {
				continue
			}
			parsed, err := elf.Open(image.Path)
			if err != nil {
				t.Fatal("metadata variant is not a real parsed ELF image")
			}
			found := false
			for _, program := range parsed.Progs {
				found = found || program.Type == elf.PT_INTERP
			}
			if parsed.Close() != nil || found != (image.Kind == "PT_INTERP") {
				t.Fatal("adapter metadata control differs")
			}
		}
	}
	if runtime.GOOS == "darwin" {
		image, err := macho.Open(variants[0].Path)
		if err != nil {
			t.Fatal("Darwin adapter control is not a Mach-O image")
		}
		if image.Close() != nil {
			t.Fatal("close Darwin adapter control")
		}
	}
	for _, tc := range variants {
		t.Run(tc.Kind, func(t *testing.T) {
			if tc.Kind == "unreadable" && os.Geteuid() == 0 {
				t.Skip("root bypasses the fixture's file read permission")
			}
			restore := launchenv.SetAdapterExecutableForTest(tc.Path)
			defer restore()
			path, err := launchenv.CaptureExecutable()
			if runtime.GOOS == "linux" && tc.Kind != "built adapter" {
				var unavailable *launchenv.UnavailableError
				if path != "" || !errors.As(err, &unavailable) || err.Error() != "private launch environment adapter unavailable" {
					t.Fatalf("adapter metadata lacked its fixed typed refusal (%T)", err)
				}
				name, _ := errnames.Classify(err)
				if name != "ErrInternal" {
					t.Fatalf("adapter refusal name differs (%T; values withheld)", err)
				}
			} else if err != nil || path != tc.Path {
				t.Fatalf("platform adapter control refused (%T)", err)
			}
		})
	}
}
