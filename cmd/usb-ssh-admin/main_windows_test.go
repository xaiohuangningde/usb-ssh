package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAssistantExecutableSelectsPackageLayout(t *testing.T) {
	root := t.TempDir()
	localized := filepath.Join(root, "启动SSH.exe")
	if err := os.WriteFile(localized, nil, 0600); err != nil {
		t.Fatal(err)
	}
	programs := filepath.Join(root, "程序")
	if err := os.Mkdir(programs, 0700); err != nil {
		t.Fatal(err)
	}
	if path, err := assistantExecutable(programs); err != nil || path != localized {
		t.Fatalf("nested administrator launcher selected %q, %v", path, err)
	}
	if path, err := assistantExecutable(filepath.Join(root, "other")); err == nil {
		t.Fatalf("other directory selected %q", path)
	}
	legacy := filepath.Join(programs, "USB-SSH-Assistant.exe")
	if err := os.WriteFile(legacy, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if path, err := assistantExecutable(programs); err != nil || path != legacy {
		t.Fatalf("colocated administrator launcher selected %q, %v", path, err)
	}
}
