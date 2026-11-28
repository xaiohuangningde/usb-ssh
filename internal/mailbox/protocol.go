package mailbox

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MessageLifetime    = 40 * time.Minute
	diagnosticLifetime = 10 * time.Minute
	maxClockSkew       = 30 * time.Second
	maxTextBytes       = 768
	signatureDomain    = "usb-ssh-mailbox-v1\x00"
)

var signatureEncoding = base64.RawURLEncoding.Strict()

type Message struct {
	Pair       string `json:"pair"`
	ID         string `json:"id"`
	From       string `json:"from"`
	Kind       string `json:"kind"`
	Text       string `json:"text,omitempty"`
	ReplyTo    string `json:"reply_to,omitempty"`
	IssuedUnix int64  `json:"issued_unix"`
	Signature  string `json:"signature"`
}

func Sign(message *Message, privateKey ed25519.PrivateKey) error {
	if message == nil || len(privateKey) != ed25519.PrivateKeySize {
		return errors.New("invalid message or signing key")
	}
	if err := validateMessage(*message); err != nil {
		return err
	}
	message.Signature = signatureEncoding.EncodeToString(ed25519.Sign(privateKey, signingBytes(*message)))
	return nil
}

func Verify(message Message, publicKey ed25519.PublicKey, now time.Time) error {
	if err := validateMessage(message); err != nil {
		return err
	}
	lifetime := diagnosticLifetime
	if message.Kind == "note" || message.Kind == "result" {
		lifetime = MessageLifetime
	}
	if message.IssuedUnix < now.Add(-lifetime).Unix() || message.IssuedUnix > now.Add(maxClockSkew).Unix() {
		return errors.New("message is outside the allowed time window")
	}
	if len(publicKey) != ed25519.PublicKeySize || len(message.Signature) != signatureEncoding.EncodedLen(ed25519.SignatureSize) {
		return errors.New("invalid signature or verification key")
	}
	signature, err := signatureEncoding.DecodeString(message.Signature)
	if err != nil || !ed25519.Verify(publicKey, signingBytes(message), signature) {
		return errors.New("signature verification failed")
	}
	return nil
}

func signingBytes(message Message) []byte {
	payload := struct {
		Pair       string `json:"pair"`
		ID         string `json:"id"`
		From       string `json:"from"`
		Kind       string `json:"kind"`
		Text       string `json:"text,omitempty"`
		ReplyTo    string `json:"reply_to,omitempty"`
		IssuedUnix int64  `json:"issued_unix"`
	}{message.Pair, message.ID, message.From, message.Kind, message.Text, message.ReplyTo, message.IssuedUnix}
	encoded, _ := json.Marshal(payload)
	return append([]byte(signatureDomain), encoded...)
}

func validateMessage(message Message) error {
	if !validIdentifier(message.Pair) || !validIdentifier(message.ID) || message.IssuedUnix <= 0 {
		return errors.New("invalid pair, message identifier or timestamp")
	}
	if message.From != "manager" && message.From != "field" {
		return errors.New("invalid sender role")
	}
	switch message.Kind {
	case "note":
		if validText(message.Text) && (message.ReplyTo == "" || validIdentifier(message.ReplyTo)) {
			return nil
		}
	case "result":
		if message.From == "field" && validText(message.Text) && validIdentifier(message.ReplyTo) {
			return nil
		}
	case "status", "network", "retry":
		if message.From == "manager" && message.Text == "" && message.ReplyTo == "" {
			return nil
		}
	}
	return errors.New("message does not match the permitted kind for its sender")
}

func validIdentifier(value string) bool {
	if len(value) < 12 || len(value) > 64 {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validText(value string) bool {
	if len(value) > maxTextBytes || strings.TrimSpace(value) == "" || !utf8.ValidString(value) {
		return false
	}
	for _, c := range value {
		if unicode.IsControl(c) && c != '\n' {
			return false
		}
	}
	return true
}
