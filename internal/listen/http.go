package listen

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	httpHeaderLimit  = 16 << 10
	httpReaderLimit  = 16
	httpReadTimeout  = 5 * time.Second
	httpWriteTimeout = 5 * time.Second
	httpIdleTimeout  = 30 * time.Second
)

type httpRoute struct {
	source  string
	path    string
	handler func(*admission, func(Envelope, string), chan struct{}) http.Handler
}

// httpRouter coordinates one shared loopback HTTP server across all selected
// HTTP webhook sources in a Capture run. It binds listen.http.addr lazily on
// the first mounted route so non-HTTP runs never open a socket.
type httpRouter struct {
	addr     string
	listener net.Listener
	routes   []httpRoute
	byPath   map[string]bool
	readers  chan struct{}
}

func newHTTPRouter() *httpRouter {
	return &httpRouter{
		byPath:  make(map[string]bool),
		readers: make(chan struct{}, httpReaderLimit),
	}
}

func (r *httpRouter) mount(source, addr, path string, handler func(*admission, func(Envelope, string), chan struct{}) http.Handler) error {
	if source == "" || path == "" || path[0] != '/' || handler == nil {
		return errors.New("invalid HTTP webhook route")
	}
	if err := validLoopbackAddr(addr); err != nil {
		return err
	}
	if r.addr != "" && r.addr != addr {
		return errors.New("conflicting listen.http.addr values")
	}
	if r.byPath[path] {
		return errors.New("duplicate HTTP webhook path")
	}
	if r.listener == nil {
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return errors.New("loopback HTTP bind failed")
		}
		r.addr = addr
		r.listener = listener
	}
	r.byPath[path] = true
	r.routes = append(r.routes, httpRoute{
		source:  source,
		path:    path,
		handler: handler,
	})
	return nil
}

func (r *httpRouter) hasRoutes() bool {
	return len(r.routes) > 0
}

func (r *httpRouter) close() {
	if r.listener != nil {
		_ = r.listener.Close()
		r.listener = nil
	}
}

func (r *httpRouter) preparedSource(receipts map[string]func(Envelope, string)) preparedSource {
	return preparedSource{
		name: r.routes[0].source,
		run: func(ctx context.Context, a *admission, _ func(Envelope, string)) error {
			return r.serve(ctx, a, receipts)
		},
		cleanup: r.close,
	}
}

func (r *httpRouter) serve(ctx context.Context, a *admission, receipts map[string]func(Envelope, string)) error {
	defer r.close()
	emit := func(source, outcome string) {
		if receipt := receipts[source]; receipt != nil {
			receipt(Envelope{}, outcome)
		}
	}
	for _, route := range r.routes {
		emit(route.source, "connecting")
	}
	exact := make(map[string]http.Handler, len(r.routes))
	var prefixes []httpPrefixRoute
	for _, route := range r.routes {
		receipt := receipts[route.source]
		if receipt == nil {
			receipt = func(Envelope, string) {}
		}
		handler := route.handler(a, receipt, r.readers)
		if strings.HasSuffix(route.path, "/") {
			prefixes = append(prefixes, httpPrefixRoute{prefix: route.path, handler: handler})
		} else {
			exact[route.path] = handler
		}
	}
	server := &http.Server{
		Handler:                      httpRouterHandler(exact, prefixes),
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            httpReadTimeout,
		ReadTimeout:                  httpReadTimeout,
		WriteTimeout:                 httpWriteTimeout,
		IdleTimeout:                  httpIdleTimeout,
		MaxHeaderBytes:               httpHeaderLimit,
		ErrorLog:                     log.New(io.Discard, "", 0),
	}
	server.SetKeepAlivesEnabled(false)
	done := make(chan error, 1)
	go func() { done <- server.Serve(&headerLimitListener{Listener: r.listener}) }()
	for _, route := range r.routes {
		emit(route.source, "connected")
	}
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), httpReadTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
		<-done
		for _, route := range r.routes {
			emit(route.source, "stopped")
		}
		return nil
	case err := <-done:
		for _, route := range r.routes {
			emit(route.source, "stopped")
		}
		if errors.Is(err, http.ErrServerClosed) || ctx.Err() != nil {
			return nil
		}
		return errors.New("loopback HTTP source failed")
	}
}

type httpPrefixRoute struct {
	prefix  string
	handler http.Handler
}

func httpRouterHandler(exact map[string]http.Handler, prefixes []httpPrefixRoute) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != r.URL.Path {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if handler, ok := exact[r.URL.Path]; ok {
			handler.ServeHTTP(w, r)
			return
		}
		for _, route := range prefixes {
			if strings.HasPrefix(r.URL.Path, route.prefix) {
				route.handler.ServeHTTP(w, r)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
}

func validLoopbackAddr(addr string) error {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("listen.http.addr must be a literal loopback IP and port")
	}
	ip := net.ParseIP(host)
	port, portErr := strconv.ParseUint(portText, 10, 16)
	if ip == nil || !ip.IsLoopback() || portErr != nil || port == 0 || strconv.FormatUint(port, 10) != portText {
		return errors.New("listen.http.addr must be a literal loopback IP and port from 1 to 65535")
	}
	return nil
}

type headerLimitListener struct{ net.Listener }

func (listener *headerLimitListener) Accept() (net.Conn, error) {
	connection, err := listener.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &headerLimitConn{Conn: connection}, nil
}

type headerLimitConn struct {
	net.Conn
	header     []byte
	pending    []byte
	complete   bool
	rejected   bool
	pendingErr error
}

func (connection *headerLimitConn) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if len(connection.pending) > 0 {
		return connection.readPending(buffer)
	}
	if connection.rejected {
		return 0, io.EOF
	}
	if connection.complete {
		return connection.Conn.Read(buffer)
	}
	for {
		readSize := len(buffer)
		if remaining := httpHeaderLimit + 1 - len(connection.header); readSize > remaining {
			readSize = remaining
		}
		chunk := make([]byte, readSize)
		n, err := connection.Conn.Read(chunk)
		if n > 0 {
			connection.header = append(connection.header, chunk[:n]...)
			if end := bytes.Index(connection.header, []byte("\r\n\r\n")); end >= 0 {
				if end+4 > httpHeaderLimit {
					return connection.rejectHeader()
				}
				connection.complete = true
				connection.pending = connection.header
				connection.header = nil
				connection.pendingErr = err
				return connection.readPending(buffer)
			}
			if len(connection.header) > httpHeaderLimit {
				return connection.rejectHeader()
			}
		}
		if err != nil {
			return 0, err
		}
	}
}

func (connection *headerLimitConn) readPending(buffer []byte) (int, error) {
	n := copy(buffer, connection.pending)
	connection.pending = connection.pending[n:]
	if len(connection.pending) == 0 && connection.pendingErr != nil {
		err := connection.pendingErr
		connection.pendingErr = nil
		return n, err
	}
	return n, nil
}

func (connection *headerLimitConn) rejectHeader() (int, error) {
	connection.rejected = true
	_, _ = io.WriteString(connection.Conn, "HTTP/1.1 431 Request Header Fields Too Large\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	return 0, io.EOF
}
