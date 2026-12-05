package server

import (
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"axctl/pkg/ipc"
)

func TestEventClientSerializesMessagesInOrder(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	ec := newEventClient(serverConn)
	go ec.writeLoop()
	defer ec.close()
	defer clientConn.Close()

	if err := clientConn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(clientConn)
	for _, want := range []string{"Event.First", "Event.Second", "Event.Third"} {
		data, err := json.Marshal(Notification{JSONRPC: "2.0", Method: want})
		if err != nil {
			t.Fatal(err)
		}
		if !ec.enqueue(append(data, '\n')) {
			t.Fatalf("enqueue %s failed", want)
		}
	}

	for _, want := range []string{"Event.First", "Event.Second", "Event.Third"} {
		var got Notification
		if err := dec.Decode(&got); err != nil {
			t.Fatalf("decode %s: %v", want, err)
		}
		if got.Method != want {
			t.Fatalf("notification order = %q, want %q", got.Method, want)
		}
	}
}

func TestEventClientClosesConnectionWhenQueueIsFull(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	ec := newEventClient(serverConn)
	defer clientConn.Close()

	for i := 0; i < cap(ec.out); i++ {
		if !ec.enqueue([]byte(fmt.Sprintf("message-%d\n", i))) {
			t.Fatalf("enqueue %d failed before queue filled", i)
		}
	}
	if ec.enqueue([]byte("overflow\n")) {
		t.Fatal("enqueue succeeded after queue was full")
	}
	select {
	case <-ec.done:
	default:
		t.Fatal("queue overflow did not close the client")
	}
}

func TestWindowUrgentNotificationUsesSubscriberQueue(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	ec := newEventClient(serverConn)
	go ec.writeLoop()
	defer ec.close()
	defer clientConn.Close()

	s := &Server{
		cache:   ipc.NewStateCache(),
		clients: map[net.Conn]*eventClient{serverConn: ec},
	}
	s.broadcastEvent("Event.WindowUrgent", map[string]interface{}{
		"address": "0x123",
		"urgent":  true,
	})

	if err := clientConn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var got Notification
	if err := json.NewDecoder(clientConn).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Method != "Event.WindowUrgent" {
		t.Fatalf("notification method = %q, want Event.WindowUrgent", got.Method)
	}
}

func TestSubscribeResendsStateDumpAfterReconnect(t *testing.T) {
	s := &Server{
		cache:   ipc.NewStateCache(),
		clients: make(map[net.Conn]*eventClient),
	}

	for attempt := 0; attempt < 2; attempt++ {
		serverConn, clientConn := net.Pipe()
		done := make(chan struct{})
		go func() {
			s.handleConnection(serverConn)
			close(done)
		}()

		if err := clientConn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		request := fmt.Sprintf("{\"id\":%d,\"method\":\"System.Subscribe\"}\n", attempt+1)
		if _, err := clientConn.Write([]byte(request)); err != nil {
			t.Fatal(err)
		}

		dec := json.NewDecoder(clientConn)
		var first map[string]json.RawMessage
		if err := dec.Decode(&first); err != nil {
			t.Fatal(err)
		}
		var method string
		if err := json.Unmarshal(first["method"], &method); err != nil {
			t.Fatalf("decode first message method: %v", err)
		}
		if method != "State.Dump" {
			t.Fatalf("first message after subscribe = %q, want State.Dump", method)
		}

		var response map[string]json.RawMessage
		if err := dec.Decode(&response); err != nil {
			t.Fatal(err)
		}
		var result string
		if err := json.Unmarshal(response["result"], &result); err != nil {
			t.Fatalf("decode subscribe response: %v", err)
		}
		if result != "subscribed" {
			t.Fatalf("subscribe result = %q, want subscribed", result)
		}

		_ = clientConn.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("connection handler did not stop after client disconnect")
		}
	}
}
