package container

import (
	"os"
	"path/filepath"
	"testing"
)

func fakeRootfs(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "rootfs")
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSpecValidate(t *testing.T) {
	root := fakeRootfs(t)

	good := Spec{ID: "web-1", Rootfs: root, Command: []string{"/bin/sh"}}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}

	cases := []struct {
		name string
		spec Spec
	}{
		{"bad id chars", Spec{ID: "Web_1", Rootfs: root, Command: []string{"/bin/sh"}}},
		{"id too short", Spec{ID: "w", Rootfs: root, Command: []string{"/bin/sh"}}},
		{"relative rootfs", Spec{ID: "web-1", Rootfs: "rootfs", Command: []string{"/bin/sh"}}},
		{"missing sh", Spec{ID: "web-1", Rootfs: t.TempDir(), Command: []string{"/bin/sh"}}},
		{"no command", Spec{ID: "web-1", Rootfs: root}},
		{"negative mem", Spec{ID: "web-1", Rootfs: root, Command: []string{"/bin/sh"}, MemMax: -1}},
	}
	for _, c := range cases {
		if err := c.spec.Validate(); err == nil {
			t.Errorf("%s: expected error, got nil", c.name)
		}
	}
}
