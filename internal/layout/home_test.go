package layout_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
)

// b.n81: tilde expansion must never turn an unusable HOME into a cwd path.
func TestN81ExpandTilde(t *testing.T) {
	for _, home := range []string{"", "rel", ".", "~user", "absolute"} {
		t.Run(home, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			if home == "absolute" {
				home = t.TempDir()
			}
			t.Setenv("HOME", home)
			for _, path := range []string{"~", "~/x", "~/a/../x", "/absolute/x", "relative", "~user/x"} {
				got, err := layout.ExpandTilde(path)
				tilde := path == "~" || len(path) > 1 && path[:2] == "~/"
				if tilde && !filepath.IsAbs(home) {
					if err == nil || got != "" {
						t.Errorf("ExpandTilde(%q) = %q, %v; want empty path and refusal", path, got, err)
					}
				} else {
					want := path
					if tilde {
						want = home + path[1:]
					}
					if err != nil || got != want {
						t.Errorf("ExpandTilde(%q) = %q, %v; want %q", path, got, err, want)
					}
				}
			}
			if entries, err := os.ReadDir(cwd); err != nil || len(entries) != 0 {
				t.Errorf("cwd entries = %v, %v; want none", entries, err)
			}
		})
	}
}
