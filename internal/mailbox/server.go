package mailbox

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"
)

const (
	maxRequestBytes = 8 << 10
	maxMessages     = 128
)

type board struct {
	pair string
	keys map[string]ed25519.PublicKey

	mu       sync.Mutex
	messages []Message
}

func NewHandler(pair string, managerKey, fieldKey ed25519.PublicKey) http.Handler {
	if !validIdentifier(pair) || len(managerKey) != ed25519.PublicKeySize || len(fieldKey) != ed25519.PublicKeySize || bytes.Equal(managerKey, fieldKey) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "mailbox unavailable", http.StatusServiceUnavailable)
		})
	}
	return &board{pair: pair, keys: map[string]ed25519.PublicKey{
		"manager": slices.Clone(managerKey),
		"field":   slices.Clone(fieldKey),
	}}
}

func (b *board) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch r.URL.Path {
	case "/health":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{\"ready\":true}\n")
	case "/v1/messages":
		switch r.Method {
		case http.MethodGet:
			b.read(w, r)
		case http.MethodPost:
			b.post(w, r)
		default:
			methodNotAllowed(w, "GET, POST")
		}
	default:
		http.NotFound(w, r)
	}
}

func (b *board) read(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["to"]) != 1 {
		http.Error(w, "invalid recipient", http.StatusBadRequest)
		return
	}
	recipient := query.Get("to")
	if recipient != "manager" && recipient != "field" {
		http.Error(w, "invalid recipient", http.StatusBadRequest)
		return
	}
	items := b.messagesFor(recipient, time.Now())
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(items)
}

func (b *board) post(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	var message Message
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		malformedMessage(w, err)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		malformedMessage(w, err)
		return
	}
	now := time.Now()
	if message.Pair != b.pair || Verify(message, b.keys[message.From], now) != nil {
		http.Error(w, "message not authorized", http.StatusForbidden)
		return
	}
	switch status := b.add(message, now); status {
	case http.StatusConflict:
		http.Error(w, "message identifier already in use", status)
	case http.StatusTooManyRequests:
		http.Error(w, "mailbox is full", status)
	default:
		w.WriteHeader(status)
	}
}

func (b *board) add(message Message, now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prune(now)
	for _, existing := range b.messages {
		if existing.ID == message.ID {
			if existing == message {
				return http.StatusNoContent
			}
			return http.StatusConflict
		}
	}
	if len(b.messages) >= maxMessages {
		return http.StatusTooManyRequests
	}
	b.messages = append(b.messages, message)
	return http.StatusCreated
}

func (b *board) messagesFor(recipient string, now time.Time) []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prune(now)
	items := make([]Message, 0)
	for _, message := range b.messages {
		if message.From != recipient {
			items = append(items, message)
		}
	}
	return items
}

func (b *board) prune(now time.Time) {
	limit := now.Add(-MessageLifetime).Unix()
	b.messages = slices.DeleteFunc(b.messages, func(message Message) bool { return message.IssuedUnix < limit })
}

func malformedMessage(w http.ResponseWriter, err error) {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		http.Error(w, "message too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "invalid message JSON", http.StatusBadRequest)
}

func methodNotAllowed(w http.ResponseWriter, methods string) {
	w.Header().Set("Allow", methods)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}
