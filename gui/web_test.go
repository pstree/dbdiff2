package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		want   bool
	}{
		{name: "no origin", origin: "", want: true},
		{name: "same origin", origin: "http://127.0.0.1:18066", want: true},
		{name: "other port", origin: "http://127.0.0.1:18067", want: false},
		{name: "other host", origin: "http://evil.example.com", want: false},
	}

	for _, item := range cases {
		request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18066/", nil)
		if item.origin != "" {
			request.Header.Set("Origin", item.origin)
		}
		if got := sameOrigin(request); got != item.want {
			t.Fatalf("%s: expect %v, got %v", item.name, item.want, got)
		}
	}
}

func TestWebTransportRoutes(t *testing.T) {
	transport := newWebTransport(newEventHub())
	assets := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write([]byte("asset:" + r.URL.Path))
	})
	handler := transport.routes(assets)

	// 静态资源由 wails 的 asset handler 提供
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18066/", nil))
	if recorder.Body.String() != "asset:/" {
		t.Fatalf("unexpected body: %q", recorder.Body.String())
	}

	// 跨站的绑定调用被拒绝
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18066/wails/runtime", strings.NewReader("{}"))
	request.Header.Set("Origin", "http://evil.example.com")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("expect 403 for the cross site call, got %d", recorder.Code)
	}
}

func TestEventHubPublish(t *testing.T) {
	hub := newEventHub()
	server := httptest.NewServer(hub)
	defer server.Close()

	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("connect the event stream failed: %v", err)
	}
	defer response.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		hub.mu.Lock()
		connected := len(hub.clients) == 1
		hub.mu.Unlock()
		if connected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the event stream is not registered")
		}
		time.Sleep(10 * time.Millisecond)
	}

	hub.publish(eventLog, LogLine{Source: "cli", Line: "hello"})

	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("read the event failed: %v", err)
	}
	data := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
	var payload struct {
		Name string  `json:"name"`
		Data LogLine `json:"data"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		t.Fatalf("decode the event failed: %v", err)
	}
	if payload.Name != eventLog || payload.Data.Line != "hello" || payload.Data.Source != "cli" {
		t.Fatalf("unexpected event: %+v", payload)
	}
}
