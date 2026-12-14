package ipc

import (
	"context"
	"log"
	"net"
	"sync"
	"time"
)

const maxClients = 16

// Server listens on a Unix socket and broadcasts state snapshots to connected clients.
type Server struct {
	listener  net.Listener
	path      string
	mu        sync.Mutex
	clients   map[net.Conn]chan snapshotFrame
	lastState snapshotFrame
}

// NewServer creates a server listening on the given Unix socket path.
// It removes any stale socket file before binding, rejecting symlinks.
func NewServer(socketPath string) (*Server, error) {
	ln, err := safeListen(socketPath)
	if err != nil {
		return nil, err
	}
	return &Server{
		listener: ln,
		path:     socketPath,
		clients:  make(map[net.Conn]chan snapshotFrame),
	}, nil
}

// Accept accepts connections until ctx is cancelled. Each new client
// immediately receives the last broadcast snapshot (if any).
func (s *Server) Accept(ctx context.Context) {
	go func() {
		<-ctx.Done()
		_ = s.listener.Close()
	}()

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			// Listener closed (shutdown).
			return
		}

		s.mu.Lock()
		if s.clients == nil || len(s.clients) >= maxClients {
			s.mu.Unlock()
			_ = conn.Close()
			continue
		}
		out := make(chan snapshotFrame, 1)
		s.clients[conn] = out
		if s.lastState.line != nil {
			out <- s.lastState
		}
		s.mu.Unlock()
		go writeSnapshots(conn, out)

		// Monitor for client disconnect so dead clients are
		// removed eagerly instead of waiting for the next Broadcast.
		go func() {
			buf := make([]byte, 1)
			_, _ = conn.Read(buf) // blocks until client closes
			s.mu.Lock()
			if _, ok := s.clients[conn]; ok {
				delete(s.clients, conn)
				close(out)
				_ = conn.Close()
			}
			s.mu.Unlock()
		}()
	}
}

// The write deadline also releases clients that stopped reading without
// closing their socket. Closing the connection wakes the disconnect monitor.
func writeSnapshots(conn net.Conn, out <-chan snapshotFrame) {
	defer func() { _ = conn.Close() }()
	for frame := range out {
		data, err := frame.currentLine()
		if err != nil {
			return
		}
		if err := conn.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
			return
		}
		if _, err := conn.Write(data); err != nil {
			return
		}
	}
}

// Broadcast queues a complete NDJSON line for each client. A slow reader can
// skip superseded snapshots, but never block the daemon or other readers.
func (s *Server) Broadcast(snap StateSnapshot) {
	frame, err := newSnapshotFrame(snap)
	if err != nil {
		log.Printf("ipc: marshal error: %v", err)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.lastState = frame

	for _, out := range s.clients {
		// mu serializes sends and closes. The writer can only free space.
		select {
		case <-out:
		default:
		}
		out <- frame
	}
}

// Close shuts down the listener, closes all clients, and removes the socket file.
func (s *Server) Close() error {
	s.mu.Lock()
	for conn, out := range s.clients {
		close(out)
		_ = conn.Close()
	}
	s.clients = nil
	s.mu.Unlock()

	return closeUnixListener(s.listener, s.path)
}
