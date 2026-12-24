// Package herdrtest fakes a Herdr Core socket for tests. It imports nothing of
// internal/herdr, so that package's own tests can use it.
package herdrtest

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
)

// HelloReply is a valid hello reply; version is the raw JSON of its version
// field, and "" leaves the field out.
func HelloReply(version string) string {
	field := ""
	if version != "" {
		field = `,"version":` + version
	}
	return `{"jsonrpc":"2.0","id":1,"result":{"generation":1,"core":{"id":"` + strings.Repeat("a1", 16) + `"}` + field + `}}`
}

// Serve accepts connections on ln, which the caller owns and closes, and answers
// each one's first request with reply; an empty reply accepts and never answers.
// Every connection stays open until the test's cleanup.
func Serve(t testing.TB, ln net.Listener, reply string) {
	t.Helper()
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			go func() {
				if _, err := bufio.NewReader(conn).ReadString('\n'); err != nil || reply == "" {
					return
				}
				_, _ = fmt.Fprintln(conn, reply)
			}()
		}
	}()
}
