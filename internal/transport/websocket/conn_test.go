package websocket

import (
	"context"
	"net"
	"testing"
)

func TestConnTextRoundTripMasking(t *testing.T) {
	clientNet, serverNet := net.Pipe()
	client := NewConn(clientNet, nil, nil, true)
	server := NewConn(serverNet, nil, nil, false)
	defer client.Close()
	defer server.Close()

	errCh := make(chan error, 1)
	go func() { errCh <- client.WriteText(context.Background(), []byte("hello")) }()
	message, err := server.ReadText(context.Background())
	if err != nil {
		t.Fatalf("server ReadText() error = %v", err)
	}
	if string(message) != "hello" {
		t.Fatalf("server message = %q", message)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("client WriteText() error = %v", err)
	}
}

func TestConnLargeMessageRespectsLimit(t *testing.T) {
	clientNet, serverNet := net.Pipe()
	client := NewConn(clientNet, nil, nil, true)
	server := NewConn(serverNet, nil, nil, false)
	server.SetMaxMessageBytes(4)
	defer client.Close()
	defer server.Close()

	errCh := make(chan error, 1)
	go func() { errCh <- client.WriteText(context.Background(), []byte("too-long")) }()
	if _, err := server.ReadText(context.Background()); err == nil {
		t.Fatal("ReadText() succeeded over the limit, want error")
	}
	<-errCh
}
