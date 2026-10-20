package edgeletapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/auth"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	serverModuleName = "Edgelet API Server"
)

// Server represents the HTTP/WebSocket server
type Server struct {
	httpServer       *http.Server
	unixServer       *http.Server
	unixListener     net.Listener
	tcpListener      net.Listener
	router           *Router
	port             int
	unixSocketPath   string
	enableUnixSocket bool
	tlsCertPath      string
	tlsKeyPath       string
	readyCh          chan struct{}
	readyOnce        sync.Once
}

// NewServer creates a new Edgelet API server
func NewServer(port int) *Server {
	router := NewRouter()

	addr := fmt.Sprintf(":%d", port)
	unixPath := filepath.Join(utils.VarRun, "edgelet.sock")

	return &Server{
		router:           router,
		port:             port,
		unixSocketPath:   unixPath,
		enableUnixSocket: true,
		httpServer: &http.Server{
			Addr:         addr,
			Handler:      router,
			ReadTimeout:  15 * time.Second,
			WriteTimeout: 15 * time.Second,
			IdleTimeout:  60 * time.Second,
		},
		unixServer: &http.Server{
			Handler:      router,
			ReadTimeout:  15 * time.Second,
			WriteTimeout: 15 * time.Second,
			IdleTimeout:  60 * time.Second,
		},
		readyCh: make(chan struct{}),
	}
}

// Start starts the HTTP server
func (s *Server) Start() error {
	logging.LogInfo(serverModuleName, "Local api server starting at port: "+s.httpServer.Addr)

	if s.enableUnixSocket {
		if err := s.startUnixSocket(); err != nil {
			return err
		}
		go func() {
			if err := s.unixServer.Serve(s.unixListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logging.LogError(serverModuleName, "Unix socket local api listener error", err)
			}
		}()
	}
	_, certPath, keyPath, err := auth.EnsureEdgeletAPIPKI()
	if err != nil {
		return fmt.Errorf("failed to ensure edgeletapi TLS material: %w", err)
	}
	s.tlsCertPath = certPath
	s.tlsKeyPath = keyPath

	tcpListener, err := listenTCPWithRetry(s.httpServer.Addr, bindRetryWindow)
	if err != nil {
		// The unix socket is closed too, which removes its file: left behind, the
		// CLI took it for a daemon still starting ("retry within ~15 seconds").
		if s.unixListener != nil {
			_ = s.unixListener.Close()
		}
		return fmt.Errorf("failed to bind local api TCP listener on %s: %w", s.httpServer.Addr, err)
	}
	s.tcpListener = tcpListener

	s.readyOnce.Do(func() { close(s.readyCh) })

	cert, err := tls.LoadX509KeyPair(s.tlsCertPath, s.tlsKeyPath)
	if err != nil {
		_ = s.tcpListener.Close()
		return fmt.Errorf("failed to load edgeletapi TLS keypair: %w", err)
	}

	tlsListener := tls.NewListener(s.tcpListener, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})

	if err := s.httpServer.Serve(tlsListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown gracefully shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	logging.LogInfo(serverModuleName, "Shutting down local api server")

	var firstErr error
	if err := s.httpServer.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		firstErr = err
	}
	if s.unixServer != nil {
		if err := s.unixServer.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) && firstErr == nil {
			firstErr = err
		}
	}
	if s.unixListener != nil {
		_ = s.unixListener.Close()
	}
	if s.tcpListener != nil {
		_ = s.tcpListener.Close()
	}
	if s.enableUnixSocket {
		_ = os.Remove(s.unixSocketPath)
	}

	return firstErr
}

// Ready returns a channel closed once all API listeners are bound.
func (s *Server) Ready() <-chan struct{} {
	return s.readyCh
}

func (s *Server) startUnixSocket() error {
	if err := os.MkdirAll(filepath.Dir(s.unixSocketPath), 0755); err != nil { // #nosec G301 -- runtime dir needs traversable permissions
		return fmt.Errorf("failed to create unix socket directory: %w", err)
	}
	_ = os.Remove(s.unixSocketPath)

	listener, err := net.Listen("unix", s.unixSocketPath)
	if err != nil {
		return fmt.Errorf("failed to listen on unix socket %s: %w", s.unixSocketPath, err)
	}
	if chmodErr := os.Chmod(s.unixSocketPath, 0600); chmodErr != nil {
		_ = listener.Close()
		return fmt.Errorf("failed to set unix socket permissions: %w", chmodErr)
	}

	s.unixListener = listener

	logging.LogInfo(serverModuleName, "Local api unix socket listening at: "+s.unixSocketPath)
	return nil
}

// bindRetryWindow is how long Start waits for the local API port to come free.
var bindRetryWindow = 60 * time.Second

// listenTCPWithRetry listens on addr, retrying while the address is in use for
// up to window. The unit stops with KillMode=process, so a process the previous
// daemon left can hold the port for a while after a restart; each new daemon
// then died on the bind, and twenty quick restarts exhausted systemd's start
// limit and left the node down for good (node-25 on the cluster, 2026-10-20).
func listenTCPWithRetry(addr string, window time.Duration) (net.Listener, error) {
	deadline := time.Now().Add(window)
	delay := 500 * time.Millisecond
	for {
		l, err := net.Listen("tcp", addr)
		if err == nil || !errors.Is(err, syscall.EADDRINUSE) || time.Now().After(deadline) {
			return l, err
		}
		logging.LogWarn(serverModuleName, fmt.Sprintf("local api port %s is in use; retrying in %s", addr, delay))
		time.Sleep(delay)
		if delay < 5*time.Second {
			delay *= 2
		}
	}
}
