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
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// ErrSCGI is wrapped by every failure to frame or parse an SCGI exchange, as opposed to failing to reach the socket
var ErrSCGI = errors.New("scgi")

// SCGITransport is an http.RoundTripper that speaks SCGI, which lets a Client talk to rTorrent's network.scgi.open_port
// or network.scgi.open_local directly rather than through a web server. The request URL is only used for REQUEST_URI.
type SCGITransport struct {
	// Network is "tcp" or "unix", as accepted by net.Dial
	Network string
	// Address is host:port for tcp or the socket path for unix
	Address string
	// Timeout bounds each round trip on top of the request's own context, zero means no extra bound
	Timeout time.Duration

	dialer net.Dialer
}

// NewSCGITransport returns an SCGITransport for the given network ("tcp" or "unix") and address
func NewSCGITransport(network, address string) *SCGITransport {
	return &SCGITransport{Network: network, Address: address}
}

// RoundTrip sends req as a single SCGI request and reads the whole response before returning, since rTorrent closes
// the connection after every reply anyway
func (t *SCGITransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if t.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.Timeout)
		defer cancel()
	}

	body, err := readRequestBody(ctx, req.Body)
	if err != nil {
		return nil, err
	}

	conn, err := t.dialer.DialContext(ctx, t.Network, t.Address)
	if err != nil {
		return nil, fmt.Errorf("dialing scgi %s %s: %w", t.Network, t.Address, err)
	}
	defer conn.Close()

	resp, err := exchangeSCGI(ctx, conn, req, body)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		return nil, fmt.Errorf("scgi request to %s %s: %w", t.Network, t.Address, err)
	}
	return resp, nil
}

func readRequestBody(ctx context.Context, src io.ReadCloser) ([]byte, error) {
	if src == nil {
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		_ = src.Close()
		return nil, err
	}

	// Request bodies must allow Close to unblock Read. Only one path should close the body.
	stop := context.AfterFunc(ctx, func() { _ = src.Close() })
	body, err := io.ReadAll(src)
	if stop() {
		_ = src.Close()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, fmt.Errorf("reading request body: %w", err)
	}
	return body, nil
}

func exchangeSCGI(ctx context.Context, conn net.Conn, req *http.Request, body []byte) (*http.Response, error) {
	// Pulling the deadline in unblocks a pending read or write
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if _, err := conn.Write(encodeSCGIRequest(req, body)); err != nil {
		return nil, fmt.Errorf("writing request: %w", err)
	}
	return readSCGIResponse(bufio.NewReader(conn), req)
}

// encodeSCGIRequest frames the headers as a netstring followed by the body, with CONTENT_LENGTH first as the spec requires
func encodeSCGIRequest(req *http.Request, body []byte) []byte {
	uri := "/"
	if req.URL != nil && req.URL.RequestURI() != "" {
		uri = req.URL.RequestURI()
	}

	var hdr bytes.Buffer
	for _, kv := range [][2]string{
		{"CONTENT_LENGTH", strconv.Itoa(len(body))},
		{"SCGI", "1"},
		{"REQUEST_METHOD", req.Method},
		{"REQUEST_URI", uri},
		{"CONTENT_TYPE", req.Header.Get("Content-Type")},
	} {
		hdr.WriteString(kv[0])
		hdr.WriteByte(0)
		hdr.WriteString(kv[1])
		hdr.WriteByte(0)
	}

	out := strconv.AppendInt(nil, int64(hdr.Len()), 10)
	out = append(out, ':')
	out = append(out, hdr.Bytes()...)
	out = append(out, ',')
	return append(out, body...)
}

// We own the buffer, so the XML-RPC client can consume it without copying the reply
type bufferedBody struct{ *bytes.Buffer }

func (*bufferedBody) Close() error { return nil }

// readSCGIResponse parses the CGI-style reply, where the status comes from an optional "Status:" header
func readSCGIResponse(br *bufio.Reader, req *http.Request) (*http.Response, error) {
	mime, err := textproto.NewReader(br).ReadMIMEHeader()
	if err != nil {
		return nil, fmt.Errorf("%w: reading response headers: %w", ErrSCGI, err)
	}
	header := http.Header(mime)

	code, status := http.StatusOK, "200 OK"
	if _, ok := header["Status"]; ok {
		s := header.Get("Status")
		codeStr, _, _ := strings.Cut(s, " ")
		code, err = strconv.Atoi(codeStr)
		if err != nil || len(codeStr) != 3 || code < 100 || code > 599 {
			return nil, fmt.Errorf("%w: bad status %q", ErrSCGI, s)
		}
		status = s
		header.Del("Status")
	}

	body, err := readSCGIBody(br, header.Get("Content-Length"))
	if err != nil {
		return nil, err
	}

	return &http.Response{
		Status:        status,
		StatusCode:    code,
		Proto:         "HTTP/1.0",
		ProtoMajor:    1,
		Header:        header,
		Body:          &bufferedBody{bytes.NewBuffer(body)},
		ContentLength: int64(len(body)),
		Request:       req,
	}, nil
}

func readSCGIBody(br *bufio.Reader, contentLength string) ([]byte, error) {
	if contentLength == "" {
		body, err := io.ReadAll(br)
		if err != nil {
			return nil, fmt.Errorf("reading response body: %w", err)
		}
		return body, nil
	}

	n, err := strconv.Atoi(contentLength)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("%w: bad Content-Length %q", ErrSCGI, contentLength)
	}
	// We grow the buffer as data arrives, so that a bogus Content-Length can't make us allocate it all up front
	body, err := io.ReadAll(io.LimitReader(br, int64(n)))
	if err == nil && len(body) < n {
		return nil, fmt.Errorf("%w: reading response body: %w", ErrSCGI, io.ErrUnexpectedEOF)
	}
	if err != nil {
		return nil, fmt.Errorf("reading response body: %w", err)
	}
	return body, nil
}
