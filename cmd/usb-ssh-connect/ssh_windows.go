package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
)

const privateSSHPort = "47180"

type hostPin struct {
	Device      string `json:"device"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key"`
}

func connectTarget(peer target) (*ssh.Client, error) {
	userDir, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	identity, err := readLocalFile(filepath.Join(userDir, ".ssh", "id_usb_ssh"), 64<<10)
	if err != nil {
		return nil, errors.New("无法读取本机 SSH 私钥 .ssh/id_usb_ssh。")
	}
	signer, err := ssh.ParsePrivateKey(identity)
	if err != nil {
		return nil, errors.New("无法使用本机 SSH 私钥 .ssh/id_usb_ssh。")
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	pinPath := filepath.Join(configDir, "USB SSH Connect", "hosts", peer.name+".json")
	previous, err := loadHostPin(pinPath, peer.name)
	if err != nil {
		return nil, err
	}
	var observed hostPin
	options := &ssh.ClientConfig{
		User: "usb",
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, publicKey ssh.PublicKey) error {
			var err error
			observed, err = verifyHostPin(peer.name, previous, publicKey)
			return err
		},
	}
	address := net.JoinHostPort(peer.ip.String(), privateSSHPort)
	deadline := time.Now().Add(6 * time.Second)
	dialer := net.Dialer{Deadline: deadline}
	socket, err := dialer.Dial("tcp4", address)
	if err != nil {
		return nil, fmt.Errorf("无法连接 %s 的私网 SSH 端口 %s（%w）", peer.name, privateSSHPort, err)
	}
	if err := socket.SetDeadline(deadline); err != nil {
		_ = socket.Close()
		return nil, err
	}
	connection, channels, requests, err := ssh.NewClientConn(socket, address, options)
	if err != nil {
		_ = socket.Close()
		return nil, fmt.Errorf("%s 的 SSH 验证失败（%w）", peer.name, err)
	}
	if err := storeHostPin(pinPath, observed); err != nil {
		_ = connection.Close()
		return nil, err
	}
	if err := socket.SetDeadline(time.Time{}); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return ssh.NewClient(connection, channels, requests), nil
}

func verifyHostPin(device string, saved *hostPin, publicKey ssh.PublicKey) (hostPin, error) {
	wire := publicKey.Marshal()
	hash := sha256.Sum256(wire)
	if fmt.Sprintf("usb-ssh-%x", hash[:8]) != device {
		return hostPin{}, errors.New("设备名与 SSH 主机密钥不匹配。")
	}
	current := hostPin{device, ssh.FingerprintSHA256(publicKey), base64.StdEncoding.EncodeToString(wire)}
	if saved != nil && *saved != current {
		return hostPin{}, errors.New("完整 SSH 主机密钥与本机记录不一致。")
	}
	return current, nil
}

func loadHostPin(path, device string) (*hostPin, error) {
	data, err := readLocalFile(path, 16<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("无法读取 %s 的本机主机密钥记录（%w）", device, err)
	}
	var saved hostPin
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil, errors.New("本机 SSH 主机密钥记录无效。")
	}
	wire, err := base64.StdEncoding.DecodeString(saved.PublicKey)
	if err != nil {
		return nil, errors.New("本机 SSH 主机密钥记录无效。")
	}
	key, err := ssh.ParsePublicKey(wire)
	if err != nil {
		return nil, errors.New("本机 SSH 主机密钥记录无效。")
	}
	if _, err := verifyHostPin(device, &saved, key); err != nil {
		return nil, err
	}
	return &saved, nil
}

func storeHostPin(path string, observed hostPin) error {
	previous, err := loadHostPin(path, observed.Device)
	if err != nil {
		return err
	}
	if previous != nil {
		if *previous == observed {
			return nil
		}
		return errors.New("完整 SSH 主机密钥与本机记录不一致。")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".pin-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(observed)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	from, err := windows.UTF16PtrFromString(file.Name())
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
	if err == nil {
		return nil
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
		concurrent, readErr := loadHostPin(path, observed.Device)
		if readErr != nil {
			return readErr
		}
		if concurrent != nil && *concurrent == observed {
			return nil
		}
		return errors.New("完整 SSH 主机密钥与本机记录不一致。")
	}
	return fmt.Errorf("无法保存本机 SSH 主机密钥记录（%w）", err)
}

func readLocalFile(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, errors.New("文件大小超出限制。")
	}
	return data, err
}
