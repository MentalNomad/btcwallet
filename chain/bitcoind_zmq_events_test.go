package chain

import (
	"errors"
	"io"
	"net"
	"testing"
)

type zmqTimeoutError struct{}

func (zmqTimeoutError) Error() string   { return "i/o timeout" }
func (zmqTimeoutError) Timeout() bool   { return true }
func (zmqTimeoutError) Temporary() bool { return true }

func TestHandleZMQReceiveError(t *testing.T) {
	closedQuit := make(chan struct{})
	close(closedQuit)
	openQuit := make(chan struct{})

	tests := []struct {
		name       string
		quit       <-chan struct{}
		err        error
		wantReturn bool
	}{
		{
			name:       "shutdown exits",
			quit:       closedQuit,
			err:        errors.New("receive failed"),
			wantReturn: true,
		},
		{
			name:       "eof exits",
			quit:       openQuit,
			err:        io.EOF,
			wantReturn: true,
		},
		{
			name: "wrapped closed socket exits",
			quit: openQuit,
			err: &net.OpError{
				Op:  "read",
				Net: "tcp",
				Err: net.ErrClosed,
			},
			wantReturn: true,
		},
		{
			name:       "timeout retries",
			quit:       openQuit,
			err:        zmqTimeoutError{},
			wantReturn: false,
		},
		{
			name:       "transient error retries",
			quit:       openQuit,
			err:        errors.New("unexpected frame"),
			wantReturn: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := handleZMQReceiveError(
				test.quit, rawTxZMQCommand, test.err,
			)
			if got != test.wantReturn {
				t.Fatalf("terminal = %t, want %t", got, test.wantReturn)
			}
		})
	}
}
