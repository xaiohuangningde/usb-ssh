package mailbox

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testPair = "paired-account-1"

type testBoard struct {
	http.Handler
	manager ed25519.PrivateKey
	field   ed25519.PrivateKey
}

func newTestBoard(t *testing.T) testBoard {
	t.Helper()
	manager, managerSecret := testSigningKey(t)
	field, fieldSecret := testSigningKey(t)
	return testBoard{NewHandler(testPair, manager, field), managerSecret, fieldSecret}
}

func testSigningKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

func signedTestMessage(t *testing.T, key ed25519.PrivateKey, message Message) Message {
	t.Helper()
	if message.Pair == "" {
		message.Pair = testPair
	}
	if message.IssuedUnix == 0 {
		message.IssuedUnix = time.Now().Unix()
	}
	if err := Sign(&message, key); err != nil {
		t.Fatal(err)
	}
	return message
}

func boardPost(handler http.Handler, data []byte) int {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(data)))
	return response.Code
}

func boardMessages(t *testing.T, handler http.Handler, recipient string) []Message {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/messages?to="+recipient, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET for %s returned %d", recipient, response.Code)
	}
	var messages []Message
	if err := json.Unmarshal(response.Body.Bytes(), &messages); err != nil || messages == nil {
		t.Fatalf("expected message array, got %q (%v)", response.Body.String(), err)
	}
	return messages
}

func TestBoardDeliversOnlyOppositeRole(t *testing.T) {
	board := newTestBoard(t)
	task := signedTestMessage(t, board.manager, Message{ID: "diagnostics-001", From: "manager", Kind: "status"})
	report := signedTestMessage(t, board.field, Message{ID: "diagnostics-002", From: "field", Kind: "result", ReplyTo: task.ID, Text: "SSH 正在运行"})
	for _, item := range []Message{task, report} {
		data, _ := json.Marshal(item)
		if code := boardPost(board, data); code != http.StatusCreated {
			t.Fatalf("POST returned %d", code)
		}
	}
	for role, want := range map[string]Message{"manager": report, "field": task} {
		got := boardMessages(t, board, role)
		if len(got) != 1 || got[0] != want {
			t.Fatalf("%s received %+v, want only %+v", role, got, want)
		}
	}
}

func TestBoardRejectsUnauthorizedMessages(t *testing.T) {
	board := newTestBoard(t)
	valid := signedTestMessage(t, board.manager, Message{ID: "diagnostics-001", From: "manager", Kind: "status"})
	tampered := valid
	tampered.Kind = "retry"
	wrongRole := signedTestMessage(t, board.field, Message{ID: "diagnostics-002", From: "manager", Kind: "status"})
	wrongBoard := signedTestMessage(t, board.manager, Message{Pair: "paired-account-2", ID: "diagnostics-003", From: "manager", Kind: "status"})
	stale := signedTestMessage(t, board.manager, Message{ID: "diagnostics-004", From: "manager", Kind: "status", IssuedUnix: time.Now().Add(-11 * time.Minute).Unix()})
	for name, message := range map[string]Message{"tampered": tampered, "wrong role": wrongRole, "wrong board": wrongBoard, "stale": stale} {
		t.Run(name, func(t *testing.T) {
			data, _ := json.Marshal(message)
			if code := boardPost(board, data); code != http.StatusForbidden {
				t.Fatalf("unauthorized POST returned %d", code)
			}
		})
	}
	if got := boardMessages(t, board, "field"); len(got) != 0 {
		t.Fatalf("unauthorized messages appeared in inbox: %+v", got)
	}
}

func TestBoardRetainsNotesAndResultsForFortyMinutes(t *testing.T) {
	fixture := newTestBoard(t)
	now := time.Now()
	issued := now.Add(-39 * time.Minute)
	for _, original := range []Message{
		{ID: "record-note-001", From: "manager", Kind: "note", Text: "公开留言"},
		{ID: "record-result-001", From: "field", Kind: "result", ReplyTo: "diagnostics-001", Text: "SSH 已就绪"},
	} {
		key, recipient := fixture.manager, "field"
		if original.From == "field" {
			key, recipient = fixture.field, "manager"
		}
		original.IssuedUnix = issued.Unix()
		fresh := signedTestMessage(t, key, original)
		if code := boardPost(fixture, marshalMessage(t, fresh)); code != http.StatusCreated {
			t.Fatalf("39-minute-old %s returned HTTP %d", original.Kind, code)
		}
		original.ID += "-expired"
		expiredTime := now.Add(-41 * time.Minute)
		original.IssuedUnix = expiredTime.Unix()
		expired := signedTestMessage(t, key, original)
		if code := boardPost(fixture, marshalMessage(t, expired)); code != http.StatusForbidden {
			t.Fatalf("41-minute-old %s returned HTTP %d", original.Kind, code)
		}
		stored := fixture.Handler.(*board)
		if code := stored.add(expired, expiredTime); code != http.StatusCreated {
			t.Fatalf("could not set up historical %s: HTTP %d", original.Kind, code)
		}
		if messages := boardMessages(t, fixture, recipient); !slices.Equal(messages, []Message{fresh}) {
			t.Fatalf("inbox for %s must retain only the 39-minute-old %s: %+v", recipient, original.Kind, messages)
		}
	}
}

func TestBoardDiagnosticHistoryDoesNotReachFieldClientAfterTenMinutes(t *testing.T) {
	fixture := newTestBoard(t)
	issued := time.Now().Add(-11 * time.Minute)
	stored := fixture.Handler.(*board)
	for _, kind := range []string{"status", "network", "retry"} {
		message := signedTestMessage(t, fixture.manager, Message{ID: "diagnostic-" + kind, From: "manager", Kind: kind, IssuedUnix: issued.Unix()})
		if code := boardPost(fixture, marshalMessage(t, message)); code != http.StatusForbidden {
			t.Fatalf("11-minute-old %s returned HTTP %d", kind, code)
		}
		if code := stored.add(message, issued); code != http.StatusCreated {
			t.Fatalf("could not set up historical %s: HTTP %d", kind, code)
		}
	}
	olderNote := signedTestMessage(t, fixture.manager, Message{ID: "retained-note-001", From: "manager", Kind: "note", Text: "历史留言", IssuedUnix: issued.Unix()})
	if code := boardPost(fixture, marshalMessage(t, olderNote)); code != http.StatusCreated {
		t.Fatalf("11-minute-old note returned HTTP %d", code)
	}
	if notes := boardMessages(t, fixture, "field"); len(notes) != 4 {
		t.Fatalf("board history must include the three old diagnostic requests and the note: %+v", notes)
	}
	host := httptest.NewServer(fixture)
	defer host.Close()
	client, err := OpenClient(ClientConfig{
		URL: host.URL, Pair: testPair, Role: "field",
		PrivateKey: encoding.EncodeToString(fixture.field.Seed()),
		PeerKey:    encoding.EncodeToString(fixture.manager.Public().(ed25519.PublicKey)),
	}, "field")
	if err != nil {
		t.Fatal(err)
	}
	if received, err := client.Read(context.Background()); err != nil || !slices.Equal(received, []Message{olderNote}) {
		t.Fatalf("field client must receive the note and drop expired diagnostics: %+v, %v", received, err)
	}
}

func marshalMessage(t *testing.T, message Message) []byte {
	t.Helper()
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBoardRetriesDoNotDuplicateMessages(t *testing.T) {
	board := newTestBoard(t)
	item := signedTestMessage(t, board.manager, Message{ID: "diagnostics-001", From: "manager", Kind: "retry"})
	payload, _ := json.Marshal(item)
	var wait sync.WaitGroup
	codes := make(chan int, 8)
	for range cap(codes) {
		wait.Go(func() { codes <- boardPost(board, payload) })
	}
	wait.Wait()
	close(codes)
	created := 0
	for code := range codes {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusNoContent:
		default:
			t.Fatalf("retry returned %d", code)
		}
	}
	if len(boardMessages(t, board, "field")) != 1 || created != 1 {
		t.Fatal("identical submissions created more than one request")
	}
	item.Kind = "network"
	item = signedTestMessage(t, board.manager, item)
	conflict, _ := json.Marshal(item)
	if code := boardPost(board, conflict); code != http.StatusConflict {
		t.Fatalf("conflicting POST returned %d", code)
	}
}

func TestSignRejectsTaskPayloadAndWrongRole(t *testing.T) {
	_, private := testSigningKey(t)
	for _, invalid := range []Message{
		{From: "field", Kind: "retry"},
		{From: "manager", Kind: "status", Text: "unexpected text"},
		{From: "manager", Kind: "shell"},
		{From: "field", Kind: "result", Text: "missing reply ID"},
		{From: "manager", Kind: "note", Text: "\x1b[2J"},
		{From: "manager", Kind: "note", Text: strings.Repeat("x", 769)},
	} {
		invalid.Pair, invalid.ID, invalid.IssuedUnix = testPair, "diagnostics-001", time.Now().Unix()
		if err := Sign(&invalid, private); err == nil {
			t.Errorf("signed unsupported message %s/%s", invalid.From, invalid.Kind)
		}
	}
}

func TestBoardBoundsInvalidRequestsAndDoesNotRedirect(t *testing.T) {
	board := newTestBoard(t)
	largeBody := []byte(`{"text":"` + strings.Repeat("x", 9000) + `"}`)
	if code := boardPost(board, largeBody); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST returned %d", code)
	}
	response := httptest.NewRecorder()
	board.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1//messages?to=field", nil))
	if response.Code != http.StatusNotFound || response.Header().Get("Location") != "" {
		t.Fatalf("invalid route returned %d with Location %q", response.Code, response.Header().Get("Location"))
	}
}
