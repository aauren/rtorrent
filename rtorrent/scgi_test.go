package rtorrent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/rpc"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type scgiRequest struct {
	headers map[string]string
	body    []byte
}

// readSCGIRequest parses a netstring header block and the body that follows it, the server half of encodeSCGIRequest
func readSCGIRequest(r *bufio.Reader) (*scgiRequest, error) {
	lenStr, err := r.ReadString(':')
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(strings.TrimSuffix(lenStr, ":"))
	if err != nil {
		return nil, err
	}
	block := make([]byte, n+1)
	if _, err := io.ReadFull(r, block); err != nil {
		return nil, err
	}
	if block[n] != ',' {
		return nil, fmt.Errorf("netstring not terminated by a comma: %q", block[n])
	}

	parts := strings.Split(string(block[:n]), "\x00")
	headers := make(map[string]string)
	for i := 0; i+1 < len(parts); i += 2 {
		headers[parts[i]] = parts[i+1]
	}

	cl, err := strconv.Atoi(headers["CONTENT_LENGTH"])
	if err != nil {
		return nil, err
	}
	body := make([]byte, cl)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return &scgiRequest{headers: headers, body: body}, nil
}

// serveSCGI answers every connection on ln with reply(request), or holds it open without answering if reply is nil
func serveSCGI(t *testing.T, ln net.Listener, reply func(*scgiRequest) string) {
	t.Helper()
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				req, err := readSCGIRequest(bufio.NewReader(conn))
				if err != nil {
					t.Errorf("fake scgi server failed to parse request: %v", err)
					return
				}
				if reply == nil {
					_, _ = io.Copy(io.Discard, conn)
					return
				}
				_, _ = io.WriteString(conn, reply(req))
			}()
		}
	}()
}

func xmlRPCReply(t *testing.T, out any) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, writeXMLRPC(&buf, out))
	return fmt.Sprintf("Status: 200 OK\r\nContent-Type: text/xml\r\nContent-Length: %d\r\n\r\n%s", buf.Len(), buf.String())
}

func TestSCGITransport_ClientRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		network string
		listen  func(t *testing.T) net.Listener
	}{
		{
			name:    "tcp",
			network: "tcp",
			listen: func(t *testing.T) net.Listener {
				ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
				require.NoError(t, err)
				return ln
			},
		},
		{
			name:    "unix",
			network: "unix",
			listen: func(t *testing.T) net.Listener {
				ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(t.TempDir(), "scgi.sock"))
				require.NoError(t, err)
				return ln
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ln := tt.listen(t)
			got := make(chan *scgiRequest, 1)
			reply := xmlRPCReply(t, testBytes)
			serveSCGI(t, ln, func(r *scgiRequest) string {
				got <- r
				return reply
			})

			c, err := New("http://scgi/RPC2", NewSCGITransport(tt.network, ln.Addr().String()))
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })

			rate, err := c.DownloadRate(t.Context())
			require.NoError(t, err)
			assert.Equal(t, testBytes, rate)

			req := <-got
			assert.Equal(t, "1", req.headers["SCGI"])
			assert.Equal(t, http.MethodPost, req.headers["REQUEST_METHOD"])
			assert.Equal(t, "/RPC2", req.headers["REQUEST_URI"])
			assert.Equal(t, "text/xml", req.headers["CONTENT_TYPE"])
			assert.Equal(t, strconv.Itoa(len(req.body)), req.headers["CONTENT_LENGTH"])
			assert.Contains(t, string(req.body), "<methodName>throttle.global_down.rate</methodName>")
		})
	}
}

func TestEncodeSCGIRequest(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://scgi/RPC2", nil)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "text/xml")

	want := "84:CONTENT_LENGTH\x004\x00SCGI\x001\x00REQUEST_METHOD\x00POST\x00REQUEST_URI\x00/RPC2\x00CONTENT_TYPE\x00text/xml\x00,body"
	assert.Equal(t, want, string(encodeSCGIRequest(req, []byte("body"))))
}

func TestSCGITransport_Responses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		reply    string
		wantCode int
		wantBody string
		wantErr  error
	}{
		{
			name:     "rtorrent style reply",
			reply:    "Status: 200 OK\r\nContent-Type: text/xml\r\nContent-Length: 5\r\n\r\nhello",
			wantCode: http.StatusOK,
			wantBody: "hello",
		},
		{
			name:     "no status header defaults to 200",
			reply:    "Content-Type: text/xml\r\nContent-Length: 5\r\n\r\nhello",
			wantCode: http.StatusOK,
			wantBody: "hello",
		},
		{
			name:     "error status is passed through",
			reply:    "Status: 500 Internal Server Error\r\nContent-Length: 4\r\n\r\noops",
			wantCode: http.StatusInternalServerError,
			wantBody: "oops",
		},
		{
			name:     "no content length reads until close",
			reply:    "Status: 200 OK\r\n\r\nall of it",
			wantCode: http.StatusOK,
			wantBody: "all of it",
		},
		{
			name:    "unparseable status",
			reply:   "Status: nope\r\n\r\n",
			wantErr: ErrSCGI,
		},
		{
			name:    "unparseable content length",
			reply:   "Content-Length: -3\r\n\r\n",
			wantErr: ErrSCGI,
		},
		{
			name:    "truncated body",
			reply:   "Content-Length: 50\r\n\r\nshort",
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name:    "content length far beyond the body",
			reply:   "Content-Length: 9223372036854775807\r\n\r\nshort",
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name:    "no headers at all",
			reply:   "",
			wantErr: ErrSCGI,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			serveSCGI(t, ln, func(*scgiRequest) string { return tt.reply })

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://scgi/RPC2", strings.NewReader("x"))
			require.NoError(t, err)

			resp, err := NewSCGITransport("tcp", ln.Addr().String()).RoundTrip(req)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				require.ErrorIs(t, err, ErrSCGI)
				return
			}
			require.NoError(t, err)
			defer resp.Body.Close()

			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, tt.wantCode, resp.StatusCode)
			assert.Equal(t, tt.wantBody, string(body))
			assert.Empty(t, resp.Header.Get("Status"), "Status is consumed rather than left as a header")
		})
	}
}

func TestSCGIReusesResponseBuffer(t *testing.T) {
	t.Parallel()

	r := bufio.NewReader(strings.NewReader("Content-Length: 5\r\n\r\nhello"))
	resp, err := readSCGIResponse(r, nil)
	require.NoError(t, err)
	defer resp.Body.Close()

	buf := resp.Body.(*bufferedBody)
	original := buf.Bytes()
	body, err := readResponseBody(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "hello", string(body))
	assert.Same(t, &original[0], &body[0])
	assert.Zero(t, buf.Len())
}

func TestSCGIInvalidStatus(t *testing.T) {
	t.Parallel()

	for _, status := range []string{"", "+200", "0200", "-1", "099", "600", "1000"} {
		t.Run("status="+status, func(t *testing.T) {
			r := bufio.NewReader(strings.NewReader("Status: " + status + "\r\n\r\n"))
			resp, err := readSCGIResponse(r, nil)
			if resp != nil {
				defer resp.Body.Close()
			}
			require.ErrorIs(t, err, ErrSCGI)
		})
	}
}

func TestSCGITransport_Timeout(t *testing.T) {
	t.Parallel()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveSCGI(t, ln, nil)

	tr := NewSCGITransport("tcp", ln.Addr().String())
	tr.Timeout = 50 * time.Millisecond

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://scgi/RPC2", strings.NewReader("x"))
	require.NoError(t, err)

	start := time.Now()
	require.ErrorIs(t, roundTripErr(tr, req), context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestSCGITransport_ContextCancel(t *testing.T) {
	t.Parallel()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveSCGI(t, ln, nil)

	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://scgi/RPC2", strings.NewReader("x"))
	require.NoError(t, err)

	time.AfterFunc(50*time.Millisecond, cancel)
	require.ErrorIs(t, roundTripErr(NewSCGITransport("tcp", ln.Addr().String()), req), context.Canceled)
}

func TestSCGITransport_DialFailure(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://scgi/RPC2", nil)
	require.NoError(t, err)

	err = roundTripErr(NewSCGITransport("unix", filepath.Join(t.TempDir(), "missing.sock")), req)

	var opErr *net.OpError
	assert.ErrorAs(t, err, &opErr, "dial failures should stay inspectable as net errors")
}

// roundTripErr is for the cases that only care about the error, closing any response that does come back
func roundTripErr(tr http.RoundTripper, req *http.Request) error {
	resp, err := tr.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

func listenSCGI(t *testing.T, reply func(*scgiRequest) string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveSCGI(t, ln, reply)
	return ln.Addr().String()
}

func scgiClient(t *testing.T, addr string, timeout time.Duration) Client {
	t.Helper()
	c, err := NewWithTimeout("http://scgi/RPC2", NewSCGITransport("tcp", addr), timeout)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestSCGIClientStopsWaiting(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		timeout time.Duration
		stop    func(Client, context.CancelFunc)
		want    error
	}{
		{"canceled", 0, func(_ Client, cancel context.CancelFunc) { cancel() }, context.Canceled},
		{"closed", 0, func(c Client, _ context.CancelFunc) { _ = c.Close() }, rpc.ErrShutdown},
		{"client timeout", 100 * time.Millisecond, func(Client, context.CancelFunc) {}, context.DeadlineExceeded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// The server reads the request and then holds the connection open, noting when we hang up
			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			t.Cleanup(func() { _ = ln.Close() })
			received, hungUp := make(chan struct{}), make(chan struct{})
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				r := bufio.NewReader(conn)
				if _, err := readSCGIRequest(r); err != nil {
					return
				}
				close(received)
				_, _ = io.Copy(io.Discard, r)
				close(hungUp)
			}()

			c := scgiClient(t, ln.Addr().String(), tt.timeout)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := callAsync(ctx, c)
			waitFor(t, received)
			tt.stop(c, cancel)

			require.ErrorIs(t, waitFor(t, done), tt.want)
			waitFor(t, hungUp)
		})
	}
}

func TestSCGIClientReplies(t *testing.T) {
	t.Parallel()

	const (
		header = "Status: 200 OK\r\nContent-Type: text/xml\r\n\r\n"
		fault  = `<?xml version="1.0"?><methodResponse><fault><value><struct>` +
			`<member><name>faultCode</name><value><i8>-506</i8></value></member>` +
			`<member><name>faultString</name><value><string>not defined</string></value></member>` +
			`</struct></value></fault></methodResponse>`
		open = `<?xml version="1.0"?><methodResponse><params><param><value><string>`
		tail = `</string></value></param></params></methodResponse>`
	)
	large := strings.Repeat("x", 4<<20)

	tests := []struct {
		name    string
		reply   string
		want    any
		wantErr error
		wantMsg string
	}{
		{name: "fault", reply: header + fault, wantErr: ErrUnsupportedMethod},
		{name: "bad status", reply: "Status: 500 Internal Server Error\r\n\r\noops", wantMsg: "bad status code - 500"},
		{name: "large reply without a length", reply: header + open + large + tail, want: large},
		{name: "not scgi", reply: "garbage", wantErr: ErrSCGI},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := scgiClient(t, listenSCGI(t, func(*scgiRequest) string { return tt.reply }), time.Minute)

			got, err := c.Call(t.Context(), testMethod)
			switch {
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
			case tt.wantMsg != "":
				require.ErrorContains(t, err, tt.wantMsg)
			default:
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestSCGIClientConcurrentCalls(t *testing.T) {
	t.Parallel()

	reply := xmlRPCReply(t, testBytes)
	addr := listenSCGI(t, func(*scgiRequest) string { return reply })
	c := scgiClient(t, addr, time.Minute)

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			got, err := c.DownloadRate(t.Context())
			if assert.NoError(t, err) {
				assert.Equal(t, testBytes, got)
			}
		})
	}
	wg.Wait()
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestSCGITransport_RequestBodyFailure(t *testing.T) {
	t.Parallel()

	want := errors.New("no body for you")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://scgi/RPC2", failingReader{want})
	require.NoError(t, err)

	require.ErrorIs(t, roundTripErr(NewSCGITransport("tcp", "127.0.0.1:1"), req), want)
}

func TestSCGITransport_RequestBodyCancellation(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		timeout time.Duration
		want    error
	}{
		{"already canceled", 0, context.Canceled},
		{"timeout during read", 50 * time.Millisecond, context.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, w := io.Pipe()
			defer w.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://scgi/RPC2", r)
			require.NoError(t, err)
			tr := NewSCGITransport("tcp", "127.0.0.1:1")
			tr.Timeout = tt.timeout
			if tt.timeout == 0 {
				cancel()
			}
			done := make(chan error, 1)
			go func() { done <- roundTripErr(tr, req) }()
			require.ErrorIs(t, waitFor(t, done), tt.want)
		})
	}
}

func TestSCGITransport_CancelDuringWrite(t *testing.T) {
	t.Parallel()

	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://scgi/RPC2", nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		resp, err := exchangeSCGI(ctx, client, req, nil)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done <- err
	}()

	// net.Pipe has no buffer, so reading one byte leaves the rest of the write blocked
	require.NoError(t, server.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = server.Read(make([]byte, 1))
	require.NoError(t, err)
	cancel()
	require.ErrorIs(t, waitFor(t, done), os.ErrDeadlineExceeded)
}
