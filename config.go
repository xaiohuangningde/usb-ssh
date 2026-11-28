package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

const (
	configFile    = "relay.json"
	controllerKey = "controller.pub"
	tunnelKey     = "relay-tunnel.key"
	loginUser     = "usb"
	maxFileSize   = 64 * 1024
)

var (
	accountName = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)
	dnsLabel    = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
)

type relayConfig struct {
	Address      string `json:"relay_address"`
	TunnelUser   string `json:"relay_tunnel_user"`
	OperatorUser string `json:"relay_operator_user"`
	Fingerprint  string `json:"relay_host_fingerprint"`
	ForwardPort  int    `json:"relay_forward_port"`
}

type settings struct {
	relayConfig
	tunnel     ssh.Signer
	controller ssh.PublicKey
}

func loadSettings(dir string) (settings, error) {
	var cfg settings
	data, err := readSmall(filepath.Join(dir, configFile))
	if err != nil {
		return cfg, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg.relayConfig); err != nil {
		return cfg, fmt.Errorf("%s 格式错误: %w", configFile, err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return cfg, fmt.Errorf("%s 只能包含一个 JSON 对象", configFile)
	}
	if err := cfg.validate(); err != nil {
		return cfg, err
	}

	cfg.controller, err = loadControllerKey(dir)
	if err != nil {
		return cfg, err
	}
	cfg.tunnel, err = readTunnelKey(dir)
	if err != nil {
		return cfg, err
	}
	if bytes.Equal(cfg.controller.Marshal(), cfg.tunnel.PublicKey().Marshal()) {
		return cfg, errors.New("Windows 登录密钥和中转密钥必须分开")
	}
	return cfg, nil
}

func loadControllerKey(dir string) (ssh.PublicKey, error) {
	data, err := readSmall(filepath.Join(dir, controllerKey))
	if err != nil {
		return nil, err
	}
	line := bytes.TrimSpace(data)
	key, _, options, rest, err := ssh.ParseAuthorizedKey(line)
	if err != nil || len(options) != 0 || len(rest) != 0 || bytes.ContainsAny(line, "\r\n") {
		return nil, fmt.Errorf("%s 需要一行 OpenSSH 公钥", controllerKey)
	}
	if _, certificate := key.(*ssh.Certificate); certificate {
		return nil, fmt.Errorf("%s 需要普通公钥，例如 ssh-ed25519", controllerKey)
	}
	return key, nil
}

func (c relayConfig) validate() error {
	host, portText, err := net.SplitHostPort(c.Address)
	port, portErr := strconv.Atoi(portText)
	if err != nil || portErr != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText || !validHost(host) {
		return errors.New("relay_address 需要填写中转机的地址和 SSH 端口，例如 relay.example.net:22")
	}
	if !accountName.MatchString(c.TunnelUser) || !accountName.MatchString(c.OperatorUser) || c.TunnelUser == c.OperatorUser {
		return errors.New("relay_tunnel_user 和 relay_operator_user 需要填写两个不同的中转机账号")
	}
	encoded, ok := strings.CutPrefix(c.Fingerprint, "SHA256:")
	digest, decodeErr := base64.RawStdEncoding.Strict().DecodeString(encoded)
	if !ok || decodeErr != nil || len(digest) != 32 || base64.RawStdEncoding.EncodeToString(digest) != encoded {
		return errors.New("relay_host_fingerprint 需要填写中转机的 SHA256: 主机指纹")
	}
	if c.ForwardPort < 1024 || c.ForwardPort > 65535 {
		return errors.New("relay_forward_port 需要是 1024 到 65535 之间的端口")
	}
	return nil
}

func validHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && !ip.IsUnspecified() && !ip.IsMulticast()
	}
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func readSmall(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("%s 超过文件大小限制", filepath.Base(path))
	}
	return bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), nil
}

func readTunnelKey(dir string) (ssh.Signer, error) {
	data, err := readSmall(filepath.Join(dir, tunnelKey))
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		return nil, fmt.Errorf("%s 无法读取。请用 --prepare 生成专用中转密钥: %w", tunnelKey, err)
	}
	return signer, nil
}

func prepareKey(dir string) (ssh.PublicKey, error) {
	signer, err := readTunnelKey(dir)
	if errors.Is(err, os.ErrNotExist) {
		_, privateKey, keyErr := ed25519.GenerateKey(rand.Reader)
		if keyErr != nil {
			return nil, keyErr
		}
		block, marshalErr := ssh.MarshalPrivateKey(privateKey, "usb-ssh-relay")
		if marshalErr != nil {
			return nil, marshalErr
		}
		path := filepath.Join(dir, tunnelKey)
		file, openErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if openErr != nil {
			return nil, openErr
		}
		_, writeErr := file.Write(pem.EncodeToMemory(block))
		if err := errors.Join(writeErr, file.Close()); err != nil {
			os.Remove(path)
			return nil, err
		}
		signer, err = ssh.NewSignerFromKey(privateKey)
	}
	if err != nil {
		return nil, err
	}
	publicKey := signer.PublicKey()
	if err := os.WriteFile(filepath.Join(dir, tunnelKey+".pub"), ssh.MarshalAuthorizedKey(publicKey), 0644); err != nil {
		return nil, err
	}
	return publicKey, nil
}
