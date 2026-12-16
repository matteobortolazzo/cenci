package herdr

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMachinesReadsLiveIdentityAndClosesWithoutSubscription(t *testing.T) {
	ln, _ := observerFixture(t)
	for _, state := range []string{"connected", "needs_login", "duplicate"} {
		var got map[string]Machine
		done := make(chan error, 1)
		ctx := t.Context()
		go func() {
			var err error
			got, err = Machines(ctx)
			done <- err
		}()
		peers := strings.Replace(onePeer, "connected", state, 1)
		if state == "duplicate" {
			peers = strings.Replace(onePeer, remoteID, localID, 1)
		}
		conn := answer(t, ln, peers, "")
		err := <-done
		if state == "duplicate" {
			if err == nil || got != nil {
				t.Fatalf("accepted conflicting identities: %v, %v", got, err)
			}
		} else if err != nil || len(got) != 2 || got[""].ID != localID || got["box"] != (Machine{Name: "box", ID: remoteID, State: state}) {
			t.Fatalf("machines for %s: %v, %v", state, got, err)
		}
		if n, err := conn.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("expected immediate close without more requests: %d bytes, %v", n, err)
		}
	}
}

func TestMachinesCancellationInterruptsHandshake(t *testing.T) {
	ln, _ := observerFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Machines(ctx)
		done <- err
	}()
	if err := ln.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled handshake: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt the handshake")
	}
}

func TestMachinesMissingSocket(t *testing.T) {
	t.Setenv("HC_SOCKET", filepath.Join(t.TempDir(), "absent.sock"))
	got, err := Machines(t.Context())
	if got != nil || err == nil || strings.Contains(err.Error(), os.Getenv("HC_SOCKET")) {
		t.Fatalf("missing socket: machines %v, err %v", got, err)
	}
}
