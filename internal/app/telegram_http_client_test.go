package app

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ccoff-abs-bot/internal/config"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestTelegramPoolsIsolateEndpointsAndReuseHTTP1(t *testing.T) {
	previous := config.AppConfig
	config.AppConfig = &config.Config{}
	t.Cleanup(func() { config.AppConfig = previous })
	var mu sync.Mutex
	peers := map[string][]string{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		peers[r.URL.Path] = append(peers[r.URL.Path], r.RemoteAddr)
		mu.Unlock()
		if r.ProtoMajor != 1 {
			t.Errorf("Telegram negotiated %s", r.Proto)
		}
		if r.Method != http.MethodPost {
			t.Errorf("SDK request used %s", r.Method)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":999,"is_bot":true,"first_name":"test"}}`)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := newTelegramHTTPClient()
	methods := []string{"getUpdates", "answerCallbackQuery", "getChatMember", "editMessageText", "sendMessage", "sendPhoto"}
	for _, method := range methods {
		c := client.clientForEndpoint(method)
		transport := c.Transport.(*http.Transport)
		transport.TLSClientConfig = &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
		defer transport.CloseIdleConnections()
	}
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/%s/%s", client)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range methods {
		for range 2 {
			if _, err := bot.MakeRequest(method, tgbotapi.Params{"chat_id": "1", "user_id": "2"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()

	used := map[string]string{}
	for _, method := range methods {
		addresses := peers["/test/"+method]
		if len(addresses) != 2 || addresses[0] != addresses[1] {
			t.Fatalf("%s did not reuse its connection: %v", method, addresses)
		}
		if other := used[addresses[0]]; other != "" {
			t.Fatalf("%s and %s shared a connection", method, other)
		}
		used[addresses[0]] = method
	}
}

func TestTelegramMembershipTimeoutRecoversWithoutRetry(t *testing.T) {
	entered := make(chan struct{})
	canceled := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Consume the POST body so the server can observe connection cancellation.
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			close(entered)
			<-r.Context().Done()
			close(canceled)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	client := newTelegramHTTPClient()
	client.membership.Timeout = 200 * time.Millisecond
	defer client.membership.CloseIdleConnections()
	result := make(chan error, 1)
	go func() {
		response, err := client.clientForEndpoint("getChatMember").Post(server.URL, "application/x-www-form-urlencoded", strings.NewReader("user_id=2"))
		if response != nil {
			response.Body.Close()
		}
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach server")
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("stalled request did not time out")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout did not release request")
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out connection was not canceled")
	}
	// A later user request must work; the failed request must not be replayed.
	client.membership.Timeout = 5 * time.Second
	response, err := client.clientForEndpoint("getChatMember").Post(server.URL, "application/x-www-form-urlencoded", strings.NewReader("user_id=2"))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("unexpected retries: calls=%d", calls)
	}
}
