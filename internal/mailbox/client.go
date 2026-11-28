package mailbox

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type ClientConfig struct {
	URL        string `json:"url"`
	Pair       string `json:"pair"`
	Role       string `json:"role"`
	PrivateKey string `json:"private_key"`
	PeerKey    string `json:"peer_key"`
	Device     string `json:"device,omitempty"`
}

type ServerConfig struct {
	Pair       string `json:"pair"`
	ManagerKey string `json:"manager_key"`
	FieldKey   string `json:"field_key"`
}

type Client struct {
	endpoint string
	pair     string
	role     string
	peerRole string
	private  ed25519.PrivateKey
	peer     ed25519.PublicKey
	http     *http.Client
}

var encoding = base64.RawURLEncoding

func NewPair(endpoint string) (ServerConfig, ClientConfig, ClientConfig, error) {
	if _, err := parseEndpoint(endpoint); err != nil {
		return ServerConfig{}, ClientConfig{}, ClientConfig{}, err
	}
	manager, managerSecret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return ServerConfig{}, ClientConfig{}, ClientConfig{}, err
	}
	field, fieldSecret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return ServerConfig{}, ClientConfig{}, ClientConfig{}, err
	}
	pair := rand.Text()
	server := ServerConfig{Pair: pair, ManagerKey: encoding.EncodeToString(manager), FieldKey: encoding.EncodeToString(field)}
	managerConfig := ClientConfig{URL: endpoint, Pair: pair, Role: "manager", PrivateKey: encoding.EncodeToString(managerSecret.Seed()), PeerKey: server.FieldKey}
	fieldConfig := ClientConfig{URL: endpoint, Pair: pair, Role: "field", PrivateKey: encoding.EncodeToString(fieldSecret.Seed()), PeerKey: server.ManagerKey}
	return server, managerConfig, fieldConfig, nil
}

func parseEndpoint(raw string) (*url.URL, error) {
	address, err := url.Parse(raw)
	if err != nil || address.Scheme != "http" || address.Hostname() == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" || (address.Path != "" && address.Path != "/") {
		return nil, errors.New("留言板需要根路径的明文 HTTP 地址")
	}
	address.Path = "/v1/messages"
	return address, nil
}

func DecodePublicKey(data string) (ed25519.PublicKey, error) {
	key, err := encoding.DecodeString(data)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("留言板公钥无效")
	}
	return ed25519.PublicKey(key), nil
}

func LoadConfig(path string, dest any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	decoder.DisallowUnknownFields()
	if len(data) > 8192 || decoder.Decode(dest) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("留言板配置文件无效")
	}
	return nil
}

func OpenClient(config ClientConfig, expectedRole string) (*Client, error) {
	endpoint, err := parseEndpoint(config.URL)
	if err != nil {
		return nil, err
	}
	if config.Role != expectedRole || (config.Role != "manager" && config.Role != "field") || !safePair(config.Pair) {
		return nil, errors.New("留言板角色或配对标识无效")
	}
	seed, err := encoding.DecodeString(config.PrivateKey)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("留言板配置缺少有效的签名密钥")
	}
	peer, err := DecodePublicKey(config.PeerKey)
	if err != nil {
		return nil, err
	}
	peerRole := "manager"
	if config.Role == "manager" {
		peerRole = "field"
	}
	return &Client{
		endpoint: endpoint.String(), pair: config.Pair, role: config.Role, peerRole: peerRole,
		private: ed25519.NewKeyFromSeed(seed), peer: peer,
		http: &http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func safePair(pair string) bool {
	if len(pair) < 12 || len(pair) > 64 {
		return false
	}
	for _, ch := range pair {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func (c *Client) PairID() string { return c.pair }

func (c *Client) Draft(kind, body, replyTo string) (Message, error) {
	return c.draft(rand.Text(), kind, body, replyTo, time.Now())
}

func (c *Client) DraftNoteAt(id, body string, issued time.Time) (Message, error) {
	now := time.Now()
	if issued.Unix() < now.Add(-MessageLifetime).Unix() || issued.Unix() > now.Add(maxClockSkew).Unix() {
		return Message{}, errors.New("留言超出投递时间范围")
	}
	return c.draft(id, "note", body, "", issued)
}

func (c *Client) draft(id, kind, body, replyTo string, issued time.Time) (Message, error) {
	message := Message{Pair: c.pair, ID: id, From: c.role, Kind: kind, Text: strings.TrimSpace(body), ReplyTo: replyTo, IssuedUnix: issued.Unix()}
	if err := Sign(&message, c.private); err != nil {
		return Message{}, err
	}
	return message, nil
}

func (c *Client) Publish(ctx context.Context, message Message) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("留言板无法访问: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("留言板拒绝发送（HTTP %d）", response.StatusCode)
	}
	return nil
}

func (c *Client) Read(ctx context.Context) ([]Message, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"?to="+c.role, nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("留言板无法访问: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("留言板拒绝读取（HTTP %d）", response.StatusCode)
	}
	var received []Message
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
	if err := decoder.Decode(&received); err != nil {
		return nil, errors.New("留言板返回了无效消息")
	}
	var valid []Message
	for _, item := range received {
		if item.Pair == c.pair && item.From == c.peerRole && Verify(item, c.peer, time.Now()) == nil {
			valid = append(valid, item)
		}
	}
	return valid, nil
}
