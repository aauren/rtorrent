// Package rtorrent implements a client for rTorrent.
package rtorrent

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/rpc"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kolo/xmlrpc"
)

//go:generate go tool mockgen -source=rtorrent.go -destination=rtorrent_moq.go -package=rtorrent -typed

var (
	// ErrUnsupportedMethod means that a method we called, or a command that DownloadDetails or ViewSizes batched, isn't available
	// over this rTorrent's XML-RPC interface. It doesn't match for commands passed to a WithDetails method.
	ErrUnsupportedMethod = errors.New("method not supported by this rTorrent")
	// ErrMethodRefused means that rTorrent refused to run the method, usually because the connection is an untrusted one
	ErrMethodRefused = errors.New("method refused on this connection")
)

// The fault codes that both of rTorrent's XML-RPC backends use for these
const (
	faultUnsupportedMethod = -506
	faultMethodRefused     = -507
)

type Client interface {
	Close() error
	DownloadTotal() (int, error)
	UploadTotal() (int, error)
	DownloadRate() (int, error)
	UploadRate() (int, error)
	Call(method string, args ...any) (any, error)

	getSliceSlice(method string, args ...string) ([][]any, error)
	getSliceSliceByHash(method string, args ...string) ([][]any, error)
	getStringSlice(method string, args ...string) ([]string, error)
	getInt(method string, arg string) (int, error)
	getString(method string, arg string) (string, error)
	commandByHash(method string, args ...string) error
	multicallByHash(infoHash string, methods ...string) ([]any, error)
}

// A XMLRPCClient is an rTorrent client.  It can be used to retrieve a variety of statistics from rTorrent.
type XMLRPCClient struct {
	addr       *url.URL
	httpClient *http.Client
	cookies    http.CookieJar

	// We allow one reply to be read and one request behind it. Channels let queued calls time out or exit on Close.
	sending chan struct{}
	reading chan struct{}
	ctx     context.Context
	cancel  context.CancelCauseFunc
	timeout time.Duration
	closed  atomic.Bool
}

// New uses a one-minute timeout per call and http.DefaultTransport if transport is nil.
func New(addr string, transport http.RoundTripper) (Client, error) {
	return NewWithTimeout(addr, transport, time.Minute)
}

// NewWithTimeout limits the time spent in the queue and on HTTP, including reading the reply. Zero disables the deadline.
func NewWithTimeout(addr string, transport http.RoundTripper, timeout time.Duration) (Client, error) {
	if timeout < 0 {
		return nil, fmt.Errorf("negative xml-rpc timeout: %v", timeout)
	}
	if transport == nil {
		transport = http.DefaultTransport
	}

	u, err := url.Parse(addr)
	if err != nil {
		return nil, fmt.Errorf("creating xml-rpc client for %q: %w", addr, err)
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("creating xml-rpc client for %q: %w", addr, err)
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	c := &XMLRPCClient{
		ctx:        ctx,
		cancel:     cancel,
		timeout:    timeout,
		sending:    make(chan struct{}, 1),
		reading:    make(chan struct{}, 1),
		addr:       u,
		httpClient: &http.Client{Transport: transport},
		cookies:    jar,
	}

	return c, nil
}

// Close cancels pending HTTP requests. Queued and future calls, including another Close, fail with rpc.ErrShutdown.
func (c *XMLRPCClient) Close() error {
	if c.closed.Swap(true) {
		return rpc.ErrShutdown
	}
	c.cancel(rpc.ErrShutdown)
	c.httpClient.CloseIdleConnections()
	return nil
}

// DownloadTotal retrieves the total number of downloaded bytes since rTorrent startup.
func (c *XMLRPCClient) DownloadTotal() (int, error) {
	return c.getInt("throttle.global_down.total", "")
}

// UploadTotal retrieves the total number of uploaded bytes since rTorrent startup.
func (c *XMLRPCClient) UploadTotal() (int, error) {
	return c.getInt("throttle.global_up.total", "")
}

// DownloadRate retrieves the current download rate in bytes from rTorrent.
func (c *XMLRPCClient) DownloadRate() (int, error) {
	return c.getInt("throttle.global_down.rate", "")
}

// UploadRate retrieves the current upload rate in bytes from rTorrent.
func (c *XMLRPCClient) UploadRate() (int, error) {
	return c.getInt("throttle.global_up.rate", "")
}

// Call runs any rTorrent command the services don't wrap and returns whatever it replies with. Arguments are sent
// as given, so a global command still needs its "" target first, like Call("throttle.global_down.max_rate.set", "",
// 1024), and a []byte is sent as base64.
func (c *XMLRPCClient) Call(method string, args ...any) (any, error) {
	send := make([]any, 0, len(args))
	for _, a := range args {
		if b, ok := a.([]byte); ok {
			a = xmlrpc.Base64(base64.StdEncoding.EncodeToString(b))
		}
		send = append(send, a)
	}

	var v any
	return v, c.call(method, send, &v)
}

// call runs the XML-RPC method and decodes into out, tagging failures with the method name because transport errors
// on their own give no clue as to which call went wrong
func (c *XMLRPCClient) call(method string, send any, out any) error {
	if err := c.roundTrip(method, send, out); err != nil {
		return fmt.Errorf("xml-rpc call %q: %w", method, err)
	}
	return nil
}

// roundTrip makes the HTTP request ourselves rather than through xmlrpc.Client, because that sits on net/rpc, which
// shuts the whole client down when a single reply fails to decode
func (c *XMLRPCClient) roundTrip(method string, send any, out any) error {
	ctx := c.ctx
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	resp, err := c.send(ctx, method, send)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	defer func() { <-c.reading }()
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("request error: bad status code - %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err != nil {
		return err
	}

	reply := xmlrpc.Response(body)
	if err := reply.Err(); err != nil {
		return tagFault(err)
	}
	if err := reply.Unmarshal(out); err != nil {
		return fmt.Errorf("reading body %w", err)
	}
	return nil
}

// On success the caller owns the read slot until it closes the body.
func (c *XMLRPCClient) send(ctx context.Context, method string, args any) (*http.Response, error) {
	select {
	case c.sending <- struct{}{}:
		defer func() { <-c.sending }()
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}

	req, err := xmlrpc.NewRequest(c.addr.String(), method, args)
	if err != nil {
		return nil, err
	}
	for _, cookie := range c.cookies.Cookies(c.addr) {
		req.AddCookie(cookie)
	}

	resp, err := c.httpClient.Do(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	c.cookies.SetCookies(c.addr, resp.Cookies())

	select {
	case c.reading <- struct{}{}:
		return resp, nil
	case <-ctx.Done():
		_ = resp.Body.Close()
		return nil, context.Cause(ctx)
	}
}

// argsToAny widens the string args into the []any the XML-RPC codec expects, prefixed by the lead arguments
func argsToAny(lead []any, args []string) []any {
	send := make([]any, 0, len(lead)+len(args))
	send = append(send, lead...)
	for _, a := range args {
		send = append(send, a)
	}
	return send
}

// getInt retrieves an integer value from the specified XML-RPC method.
func (c *XMLRPCClient) getInt(method string, arg string) (int, error) {
	var send any
	if arg != "" {
		send = arg
	}

	var v int
	return v, c.call(method, send, &v)
}

// getString retrieves a string value from the specified XML-RPC method.
func (c *XMLRPCClient) getString(method string, arg string) (string, error) {
	var send any
	if arg != "" {
		send = arg
	}

	var v string
	return v, c.call(method, send, &v)
}

// getStringSlice retrieves a slice of string values from the specified XML-RPC method.
func (c *XMLRPCClient) getStringSlice(method string, args ...string) ([]string, error) {
	var v []string
	return v, c.call(method, argsToAny([]any{""}, args), &v)
}

// getSliceSlice retrieves a slice of slice values from the specified XML-RPC method.
func (c *XMLRPCClient) getSliceSlice(method string, args ...string) ([][]any, error) {
	var v [][]any
	return v, c.call(method, argsToAny([]any{""}, args), &v)
}

// getSliceSliceByHash retrieves a slice of slice values scoped to the info-hash that must be passed as the first argument.
func (c *XMLRPCClient) getSliceSliceByHash(method string, args ...string) ([][]any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("%w: %s requires an info-hash as its first argument", ErrBadData, method)
	}

	var v [][]any
	return v, c.call(method, argsToAny([]any{args[0], ""}, args[1:]), &v)
}

// commandByHash runs a command whose target is the info-hash passed as the first argument, discarding the result
func (c *XMLRPCClient) commandByHash(method string, args ...string) error {
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("%w: %s requires an info-hash as its first argument", ErrBadData, method)
	}

	var v any
	return c.call(method, argsToAny(nil, args), &v)
}

// multicallByHash runs each method against infoHash in a single system.multicall, returning one value per method.
// A fault on any one method fails the whole call, carrying the xmlrpc.FaultError rTorrent sent for it.
func (c *XMLRPCClient) multicallByHash(infoHash string, methods ...string) ([]any, error) {
	if infoHash == "" {
		return nil, fmt.Errorf("%w: system.multicall requires an info-hash", ErrBadData)
	}

	calls := make([]multicallEntry, 0, len(methods))
	for _, m := range methods {
		calls = append(calls, multicallEntryFor(infoHash, m))
	}

	raw, err := multicall(c, calls)
	if err != nil {
		return nil, err
	}

	out := make([]any, 0, len(raw))
	for _, r := range raw {
		v, err := multicallValue(r)
		if err != nil {
			return nil, fmt.Errorf("xml-rpc call %q: %w", methods[len(out)], err)
		}
		out = append(out, v)
	}
	return out, nil
}

// multicallEntry is a struct rather than a map because newer rTorrent parsers need methodName before params, and
// map iteration order would shuffle them
type multicallEntry struct {
	MethodName string `xmlrpc:"methodName"`
	Params     []any  `xmlrpc:"params"`
}

// multicall sends the calls in one request and returns one raw result per call, for the caller to pass to multicallValue
func multicall(c Client, calls []multicallEntry) ([]any, error) {
	reply, err := c.Call("system.multicall", calls)
	if err != nil {
		return nil, err
	}
	results, ok := reply.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: system.multicall returned %T instead of a list", ErrBadData, reply)
	}
	if len(results) != len(calls) {
		return nil, fmt.Errorf("%w: system.multicall returned %d results for %d calls", ErrBadData, len(results), len(calls))
	}
	return results, nil
}

// multicallEntryFor turns a d.multicall2-style command into a system.multicall entry so the same "d.custom=label"
// spelling works in both places. rTorrent splits the part after "=" on commas, so we do the same.
func multicallEntryFor(infoHash, command string) multicallEntry {
	name, rest, hasArgs := strings.Cut(command, "=")
	params := []any{infoHash}
	if hasArgs && rest != "" {
		for a := range strings.SplitSeq(rest, ",") {
			params = append(params, a)
		}
	}
	return multicallEntry{MethodName: name, Params: params}
}

// multicallValue unwraps one system.multicall result, which is a one-element array on success or a fault struct
func multicallValue(r any) (any, error) {
	switch v := r.(type) {
	case []any:
		if len(v) != 1 {
			return nil, fmt.Errorf("%w: expected 1 value, got %d", ErrBadData, len(v))
		}
		return v[0], nil
	case map[string]any:
		// Only a struct carrying faultCode is a fault, anything else is a result shape we don't know how to unwrap
		if _, ok := v["faultCode"]; !ok {
			return nil, fmt.Errorf("%w: unexpected multicall result %T", ErrBadData, r)
		}
		fault := xmlrpc.FaultError{}
		fault.Code, _ = intFromAny(v["faultCode"])
		fault.String, _ = stringFromAny(v["faultString"])
		return nil, tagFault(fault)
	default:
		return nil, fmt.Errorf("%w: unexpected multicall result %T", ErrBadData, r)
	}
}

// tagFault adds our sentinel to a fault that has one, so that callers can use errors.Is instead of knowing the codes
func tagFault(err error) error {
	var fault xmlrpc.FaultError
	if !errors.As(err, &fault) {
		return err
	}

	switch fault.Code {
	case faultUnsupportedMethod:
		return fmt.Errorf("%w: %w", ErrUnsupportedMethod, err)
	case faultMethodRefused:
		return fmt.Errorf("%w: %w", ErrMethodRefused, err)
	default:
		return err
	}
}
