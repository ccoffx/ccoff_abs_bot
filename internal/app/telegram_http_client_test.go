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
	"ccoff-abs-bot/internal/telegram"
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
	transports := map[*http.Transport]struct{}{}
	for _, method := range methods {
		c := client.clientForEndpoint(method)
		transport := c.Transport.(*http.Transport)
		if _, seen := transports[transport]; !seen {
			if transport.IdleConnTimeout != telegram.TelegramIdleConnTimeout {
				t.Fatalf("%s idle timeout = %s, want %s", method, transport.IdleConnTimeout, telegram.TelegramIdleConnTimeout)
			}
			transport.TLSClientConfig = &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
			transports[transport] = struct{}{}
			defer transport.CloseIdleConnections()
		}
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

	conn := map[string]string{}
	for _, method := range methods {
		addresses := peers["/test/"+method]
		if len(addresses) != 2 || addresses[0] != addresses[1] {
			t.Fatalf("%s did not reuse its connection: %v", method, addresses)
		}
		conn[method] = addresses[0]
	}
	if conn["getChatMember"] != conn["sendMessage"] || conn["editMessageText"] != conn["sendMessage"] {
		t.Fatalf("membership, edits and sends did not reuse a connection: %v", conn)
	}
	unique := map[string]bool{}
	for _, method := range []string{"getUpdates", "sendPhoto", "sendMessage", "answerCallbackQuery"} {
		unique[conn[method]] = true
	}
	if len(unique) != 4 {
		t.Fatalf("polling, uploads, replies and callback answers must be isolated: %v", conn)
	}
}

func TestTelegramKeepAliveWarmsBothPoolsAfterDisconnect(t *testing.T) {
	var mu sync.Mutex
	var peers []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		peers = append(peers, r.RemoteAddr)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":999,"is_bot":true}}`)
	}))
	defer server.Close()
	client := newTelegramHTTPClient()
	bot, err := tgbotapi.NewBotAPIWithClient("test", server.URL+"/bot%s/%s", client)
	if err != nil {
		t.Fatal(err)
	}
	server.CloseClientConnections()
	now := time.Now().Add(2 * time.Hour)
	ticks := make(chan time.Time, 2)
	ticks <- now
	ticks <- now.Add(15 * time.Second)
	close(ticks)
	client.runInteractiveKeepAlive(*bot, ticks)
	for _, method := range []string{"answerCallbackQuery", "editMessageText"} {
		if _, err := bot.MakeRequest(method, nil); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(peers) != 5 || peers[1] == peers[2] || peers[1] != peers[3] || peers[2] != peers[4] {
		t.Fatalf("expected login, two probes and reuse by both interactive requests: %v", peers)
	}
}

func TestTelegramKeepAliveSkipsRecentTrafficAndRespectsRetryAfter(t *testing.T) {
	client := newTelegramHTTPClient()
	var calls []string
	transport := func(pool string) messageObserverTransport {
		return func(req *http.Request) (*http.Response, error) {
			calls = append(calls, pool+"/"+telegramEndpointFromRequest(req))
			status, body := 200, `{"ok":true,"result":{"id":999}}`
			if len(calls) == 2 {
				status, body = 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":120}}`
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
		}
	}
	client.send.Transport, client.callback.Transport = transport("send"), transport("ack")
	bot, err := tgbotapi.NewBotAPIWithClient("test", "https://telegram.invalid/bot%s/%s", client)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	client.lastCallback.Store(now.UnixNano())
	ticks := make(chan time.Time, 5)
	for _, seconds := range []int{5, 10, 30, 100, 150} {
		ticks <- now.Add(time.Duration(seconds) * time.Second)
	}
	close(ticks)
	client.runInteractiveKeepAlive(*bot, ticks)
	if got := strings.Join(calls, ","); got != "send/getMe,ack/getMe,send/getMe" {
		t.Fatalf("unexpected login and probes: %s", got)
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
	client.clientForEndpoint("getChatMember").Timeout = 200 * time.Millisecond
	defer client.clientForEndpoint("getChatMember").CloseIdleConnections()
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
	client.clientForEndpoint("getChatMember").Timeout = 5 * time.Second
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
