package mcpserver_test

import (
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/szymonrychu/any-rag/internal/mcpserver"
)

// chunkReader returns each chunk from its own Read call, then blocks on the
// release channel (so the test controls when EOF arrives) and returns EOF.
// drained is closed when Read is called with no chunks left: the transport has
// then finished processing every earlier chunk, so all requests are registered.
type chunkReader struct {
	chunks  []string
	eof     chan struct{}
	drained chan struct{}
	once    sync.Once
}

func (r *chunkReader) Read(b []byte) (int, error) {
	if len(r.chunks) > 0 {
		n := copy(b, r.chunks[0])
		if n < len(r.chunks[0]) {
			r.chunks[0] = r.chunks[0][n:]
		} else {
			r.chunks = r.chunks[1:]
		}
		return n, nil
	}
	r.once.Do(func() { close(r.drained) })
	<-r.eof
	return 0, io.EOF
}

// EOF is held back while a request read from stdin has no response, and
// released by its response or its cancellation; notifications never hold it.
func TestStdioTransportHoldsEOFWhilePending(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		// out is written to the transport after the input is read, if any.
		out string
		// wantEOF says whether Read reaches EOF after out is written.
		wantEOF bool
	}{
		{"request in split chunks held", []string{`{"jsonrpc":"2.0","id":1,"met`, `hod":"ping"}`, "\n"}, "", false},
		{"split request released by its response", []string{`{"jsonrpc":"2.0","id":1,"met`, `hod":"ping"}`, "\n"}, `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n", true},
		{"string id not released by numeric response", []string{`{"jsonrpc":"2.0","id":"1","method":"ping"}` + "\n"}, `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n", false},
		{"numeric id not released by string response", []string{`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"}, `{"jsonrpc":"2.0","id":"1","result":{}}` + "\n", false},
		{"string id released by string response", []string{`{"jsonrpc":"2.0","id":"1","method":"ping"}` + "\n"}, `{"jsonrpc":"2.0","id":"1","result":{}}` + "\n", true},
		{"cancellation releases the request", []string{`{"jsonrpc":"2.0","id":7,"method":"ping"}` + "\n" + `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}` + "\n"}, "", true},
		{"cancellation of another id does not release", []string{`{"jsonrpc":"2.0","id":7,"method":"ping"}` + "\n" + `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"7"}}` + "\n"}, "", false},
		{"notification never blocks EOF", []string{`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"}, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := &chunkReader{chunks: c.in, eof: make(chan struct{}), drained: make(chan struct{})}
			var sink strings.Builder
			tr := mcpserver.StdioTransport(in, &sink)
			conn, err := tr.Connect(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()

			// Consume every request the transport yields so the input is fully read.
			done := make(chan struct{})
			go func() {
				for {
					if _, err := conn.Read(t.Context()); err != nil {
						close(done)
						return
					}
				}
			}()
			select {
			case <-in.drained:
			case <-time.After(5 * time.Second):
				t.Fatal("transport did not consume the input")
			}
			if c.out != "" {
				msg, err := jsonrpc.DecodeMessage([]byte(c.out))
				if err != nil {
					t.Fatal(err)
				}
				if err := conn.Write(t.Context(), msg); err != nil {
					t.Fatal(err)
				}
			}
			close(in.eof)
			// A negative assertion needs only a short bound; a release must be
			// given generous time under load.
			wait := 5 * time.Second
			if !c.wantEOF {
				wait = 100 * time.Millisecond
			}
			select {
			case <-done:
				if !c.wantEOF {
					t.Fatal("EOF reached while a request was still pending")
				}
			case <-time.After(wait):
				if c.wantEOF {
					t.Fatal("EOF still held back, want it released")
				}
			}
		})
	}
}
