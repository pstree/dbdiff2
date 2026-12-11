package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	// webPort is the port of the browser server.
	webPort = 18066
	// webEventPath is the endpoint which streams the events to the browsers.
	webEventPath = "/wails/events"
)

// the ipc endpoint of the desktop window is only mounted when the transport
// implements TransportHTTPHandler.
var _ application.TransportHTTPHandler = (*webTransport)(nil)

// webTransport serves the frontend over http, so the app can also be used by a
// browser while the desktop window keeps working. The ipc is delegated to the
// http transport, the asset handler of wails is mounted next to it.
//
// The transport does not implement WailsEventListener on purpose: the events
// keep going through the ipc of the webview, the browsers get them from the
// event hub instead.
type webTransport struct {
	ipc *application.HTTPTransport
	hub *eventHub

	server *http.Server
}

// newWebTransport creates the transport which serves the browser access.
func newWebTransport(hub *eventHub) *webTransport {
	return &webTransport{
		ipc: application.NewHTTPTransport(),
		hub: hub,
	}
}

func (t *webTransport) Start(ctx context.Context, processor *application.MessageProcessor) error {
	return t.ipc.Start(ctx, processor)
}

func (t *webTransport) JSClient() []byte {
	return t.ipc.JSClient()
}

// Stop closes the browser server first, otherwise the shutdown waits for the
// open event streams.
func (t *webTransport) Stop() error {
	if t.server != nil {
		_ = t.server.Close()
	}

	return t.ipc.Stop()
}

// Handler routes the ipc requests of the desktop webview to the http transport.
// Wails only mounts the ipc endpoint of the webview when the transport provides
// this method, without it every binding call of the desktop window answers 404.
func (t *webTransport) Handler() func(next http.Handler) http.Handler {
	return t.ipc.Handler()
}

// ServeAssets is called by wails once the ipc is started, the handler serves the
// whole frontend: the assets, the runtime calls and the event stream.
func (t *webTransport) ServeAssets(assets http.Handler) error {
	addr := fmt.Sprintf(":%d", webPort)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		// the browser access is an extra, a busy port must not stop the app
		fmt.Fprintf(os.Stderr, "web access is disabled, listen on %s failed: %v\n", addr, err)
		return nil
	}

	t.server = &http.Server{Handler: t.routes(assets)}
	go func() {
		if err := t.server.Serve(listener); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "web access stopped: %v\n", err)
		}
	}()
	fmt.Fprintf(os.Stdout, "web access is available at http://localhost:%d\n", webPort)

	return nil
}

// routes builds the mux of the browser server.
func (t *webTransport) routes(assets http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(webEventPath, t.guard(t.hub))
	mux.Handle("/", t.guard(t.ipc.Handler()(assets)))

	return mux
}

// guard rejects the cross site requests, the browser server has no
// authentication so a foreign page must not be able to run the bindings.
func (t *webTransport) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if sameOrigin(r) {
			next.ServeHTTP(rw, r)
			return
		}
		http.Error(rw, "cross origin request is refused", http.StatusForbidden)
	})
}

// sameOrigin reports whether the request comes from the page of the server, a
// request without Origin comes from a client which is not a browser.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}

	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}

	return strings.EqualFold(parsed.Host, r.Host)
}

// eventHub broadcasts the events to the browsers by server sent events.
type eventHub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
}

// newEventHub creates the hub which forwards the events to the browsers.
func newEventHub() *eventHub {
	return &eventHub{clients: make(map[chan []byte]struct{})}
}

// publish sends one event to every connected browser, a slow client is skipped
// instead of blocking the compare task.
func (h *eventHub) publish(name string, data any) {
	if h == nil {
		return
	}

	payload, err := json.Marshal(struct {
		Name string `json:"name"`
		Data any    `json:"data"`
	}{Name: name, Data: data})
	if err != nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	for client := range h.clients {
		select {
		case client <- payload:
		default:
		}
	}
}

// ServeHTTP streams the events of the app to one browser.
func (h *eventHub) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	flusher, ok := rw.(http.Flusher)
	if !ok {
		http.Error(rw, "streaming is not supported", http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-cache")
	rw.Header().Set("Connection", "keep-alive")
	rw.WriteHeader(http.StatusOK)
	flusher.Flush()

	client := make(chan []byte, 64)
	h.mu.Lock()
	h.clients[client] = struct{}{}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.clients, client)
		close(client)
		h.mu.Unlock()
	}()

	// the heartbeat keeps the idle stream alive behind a proxy
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(rw, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case payload := <-client:
			if _, err := fmt.Fprintf(rw, "data: %s\n\n", payload); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
