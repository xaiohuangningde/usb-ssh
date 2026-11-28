package sshwire

import (
	"encoding/hex"
	"regexp"
)

const (
	PiTaskServerVersionV1 = "SSH-2.0-USBSSH_PI_TASK_V1"
	PiTaskServerVersion   = "SSH-2.0-USBSSH_PI_TASK_V2"
)

var deviceName = regexp.MustCompile(`^usb-ssh-[a-f0-9]{16}$`)

func ValidDeviceName(name string) bool { return deviceName.MatchString(name) }

func ValidTaskID(id string) bool {
	if len(id) != 32 {
		return false
	}
	var raw [16]byte
	_, err := hex.Decode(raw[:], []byte(id))
	return err == nil
}
