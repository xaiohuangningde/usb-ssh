package main

import (
	"strings"
	"testing"
)

func TestAgentMailUsesLiteralLoopback(t *testing.T) {
	for _, endpoint := range []string{
		"http://localhost:8765/mcp/",
		"http://192.0.2.10:8765/mcp/",
		"http://[2001:db8::1]:8765/mcp/",
		"http://user@127.0.0.1:8765/mcp/",
		"http://127.0.0.1:8765/mcp/?target=external",
		"http://127.0.0.1:8765/other/",
	} {
		if _, err := openAgentMail(endpoint, "test-token"); err == nil {
			t.Fatalf("accepted unsafe mail endpoint %q", endpoint)
		}
	}
	for _, endpoint := range []string{"http://127.0.0.1:8765/mcp/", "http://[::1]:8765/mcp/"} {
		if _, err := openAgentMail(endpoint, ""); err != nil {
			t.Fatalf("rejected loopback endpoint %q: %v", endpoint, err)
		}
	}
}

func TestAgentMailReadsMatchingSSEReply(t *testing.T) {
	const events = ": heartbeat\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}\n\n" +
		"event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":3,\ndata:  \"result\":{\"queued\":true}}\n\n"
	response, err := readAgentMailReply(strings.NewReader(events), "text/event-stream", 3)
	if err != nil || string(response.Result) != `{"queued":true}` {
		t.Fatalf("did not read reply 3: %s %v", response.Result, err)
	}
}
