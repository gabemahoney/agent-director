package clibuild

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// StartupImage is an actual built CLI or a named synthetic metadata fault.
// Only the built adapter control may be executed.
type StartupImage struct{ Kind, Path string }

// StartupImages extends the shared CLI fixture for package/API capture tests.
// It builds once, copies only into test-owned directories, and never executes
// the unreadable, script, truncated or PT_INTERP variants.
func StartupImages(t testing.TB) []StartupImage {
	t.Helper()
	adapter := filepath.Join(t.TempDir(), "agent-director")
	if err := Build(adapter); err != nil {
		t.Fatalf("build adapter control (%T)", err)
	}
	data, err := os.ReadFile(adapter)
	if err != nil {
		t.Fatal("read adapter control")
	}
	images := []StartupImage{{"built adapter", adapter}}
	for _, variant := range []struct {
		kind string
		data []byte
		mode os.FileMode
	}{
		{"non ELF", []byte("#!/bin/sh\nexit 0\n"), 0700},
		{"malformed ELF", []byte(elf.ELFMAG), 0700},
		{"unreadable", data, 0111},
	} {
		path := filepath.Join(t.TempDir(), "b-xdb-synthetic-secret-61")
		if os.WriteFile(path, variant.data, variant.mode) != nil {
			t.Fatal("write adapter metadata variant")
		}
		images = append(images, StartupImage{variant.kind, path})
	}
	if runtime.GOOS == "linux" {
		images = append(images, StartupImage{"PT_INTERP", withELFInterpreter(t, adapter)})
	}
	return images
}

// withELFInterpreter changes only a program-header type in a real ELF image.
// This metadata-only refusal image must never be executed.
func withELFInterpreter(t testing.TB, executable string) string {
	t.Helper()
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal("read built adapter image")
	}
	image, err := elf.NewFile(bytes.NewReader(data))
	if err != nil || len(image.Progs) == 0 {
		t.Fatal("adapter control lacks ELF program headers")
	}
	defer image.Close()
	for _, program := range image.Progs {
		if program.Type == elf.PT_INTERP {
			t.Fatal("adapter control already has an ELF interpreter")
		}
	}
	var offset uint64
	switch image.Class {
	case elf.ELFCLASS64:
		var header elf.Header64
		if binary.Read(bytes.NewReader(data), image.ByteOrder, &header) != nil {
			t.Fatal("read adapter ELF header")
		}
		offset = header.Phoff
	case elf.ELFCLASS32:
		var header elf.Header32
		if binary.Read(bytes.NewReader(data), image.ByteOrder, &header) != nil {
			t.Fatal("read adapter ELF header")
		}
		offset = uint64(header.Phoff)
	default:
		t.Fatal("unrecognized adapter ELF class")
	}
	if offset > uint64(len(data)) || uint64(len(data))-offset < 4 {
		t.Fatal("adapter program header is outside the image")
	}
	image.ByteOrder.PutUint32(data[offset:offset+4], uint32(elf.PT_INTERP))
	path := filepath.Join(t.TempDir(), "adapter-with-interpreter")
	if os.WriteFile(path, data, 0700) != nil {
		t.Fatal("write interpreter metadata variant")
	}
	return path
}
