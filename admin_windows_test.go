package main

import (
	"debug/pe"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPackagedAdminRequiresElevatedToken(t *testing.T) {
	dir := os.Getenv("USB_SSH_ASSISTANT_TEST_ROOT")
	if dir == "" {
		t.Skip("set USB_SSH_ASSISTANT_TEST_ROOT to check the staged executables")
	}
	launcher, err := pe.Open(filepath.Join(dir, "USB-SSH-Admin.exe"))
	if err != nil {
		t.Fatal(err)
	}
	defer launcher.Close()
	header, ok := launcher.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || header.Subsystem != 3 {
		t.Fatal("administrator entry point must be a Windows console launcher")
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("ordinary-token rejection requires a non-elevated test process")
	}
	assistant := filepath.Join(dir, "USB-SSH-Assistant.exe")
	output, err := exec.CommandContext(t.Context(), assistant, adminSessionFlag).CombinedOutput()
	var status *exec.ExitError
	if !errors.As(err, &status) || status.ExitCode() != 1 || !strings.Contains(string(output), "尚未获得 Windows 授权") {
		t.Fatalf("ordinary-token launch was not rejected: %q (%v)", output, err)
	}
}
