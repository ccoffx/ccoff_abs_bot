package abs

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAbsHTTPClientReusesLongLivedConnections(t *testing.T) {
	var mu sync.Mutex
	var peers []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		peers = append(peers, r.RemoteAddr)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()

	client := &AbsClient{BaseURL: server.URL, Token: "test", HttpClient: newAbsHTTPClient()}
	transport := client.HttpClient.Transport.(*http.Transport)
	if transport.IdleConnTimeout != absHTTPIdleConnTimeout {
		t.Fatalf("idle timeout = %s, want %s", transport.IdleConnTimeout, absHTTPIdleConnTimeout)
	}
	if transport.MaxIdleConnsPerHost != absHTTPMaxIdleConnsPerHost {
		t.Fatalf("max idle per host = %d, want %d", transport.MaxIdleConnsPerHost, absHTTPMaxIdleConnsPerHost)
	}
	defer transport.CloseIdleConnections()

	for range 2 {
		if _, code, err := client.SendRequest(http.MethodGet, "/api/users", nil); err != nil || code != http.StatusOK {
			t.Fatalf("request failed: code=%d err=%v", code, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(peers) != 2 || peers[0] != peers[1] {
		t.Fatalf("ABS requests did not reuse connection: %v", peers)
	}
}

func TestAbsHTTPClientDefaultTimeoutUnchanged(t *testing.T) {
	client := newAbsHTTPClient()
	if client.Timeout != 15*time.Second {
		t.Fatalf("client timeout = %s, want 15s", client.Timeout)
	}
	transport := client.Transport.(*http.Transport)
	if transport.DialContext == nil || transport.TLSHandshakeTimeout != 5*time.Second {
		t.Fatalf("unexpected transport dial/TLS configuration: %+v", transport)
	}
}
