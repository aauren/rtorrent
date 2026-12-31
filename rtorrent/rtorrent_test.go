package rtorrent

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/rpc"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kolo/xmlrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testBytes = 1024

	testBadMethod  = "test.bad"
	testGoodMethod = "test.good"

	truncatedReply = `<?xml version="1.0"?><methodResponse><params><param><value><i8>10`
)

func TestClientTotalsAndRates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		call   func(Client, context.Context) (int, error)
	}{
		{"download total", "throttle.global_down.total", Client.DownloadTotal},
		{"upload total", "throttle.global_up.total", Client.UploadTotal},
		{"download rate", "throttle.global_down.rate", Client.DownloadRate},
		{"upload rate", "throttle.global_up.rate", Client.UploadRate},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := testClient(t, tt.method, nil, testBytes)

			got, err := tt.call(c, t.Context())
			require.NoError(t, err)
			assert.Equal(t, testBytes, got)
		})
	}
}

func TestGetSliceSliceByHashRequiresInfoHash(t *testing.T) {
	t.Parallel()

	c := &XMLRPCClient{}
	_, err := c.getSliceSliceByHash(t.Context(), trackerListMultiCall)
	require.ErrorIs(t, err, ErrBadData)
}

func TestMulticallByHash(t *testing.T) {
	t.Parallel()

	const (
		okReply = `<?xml version="1.0"?><methodResponse><params><param><value><array><data>
<value><array><data><value><string>a name</string></value></data></array></value>
<value><array><data><value><i8>1</i8></value></data></array></value>
</data></array></value></param></params></methodResponse>`
		faultReply = `<?xml version="1.0"?><methodResponse><params><param><value><array><data>
<value><array><data><value><string>a name</string></value></data></array></value>
<value><struct><member><name>faultCode</name><value><i4>-501</i4></value></member>
<member><name>faultString</name><value><string>Could not find info-hash.</string></value></member></struct></value>
</data></array></value></param></params></methodResponse>`
		shortReply = `<?xml version="1.0"?><methodResponse><params><param><value><array><data>
<value><array><data><value><string>a name</string></value></data></array></value>
</data></array></value></param></params></methodResponse>`
		structReply = `<?xml version="1.0"?><methodResponse><params><param><value><array><data>
<value><array><data><value><string>a name</string></value></data></array></value>
<value><struct><member><name>foo</name><value><string>bar</string></value></member></struct></value>
</data></array></value></param></params></methodResponse>`
		stringReply = `<?xml version="1.0"?><methodResponse><params><param><value><string>a name</string></value></param></params>
</methodResponse>`
		nameEntry = `<value><array><data><value><string>a name</string></value></data></array></value>`
	)

	tests := []struct {
		name      string
		reply     string
		want      []any
		wantErr   error
		wantFault string
	}{
		{name: "values are unwrapped in order", reply: okReply, want: []any{testName, int64(1)}},
		{name: "a fault on one method fails the call", reply: faultReply, wantFault: "Could not find info-hash."},
		{name: "result count mismatch", reply: shortReply, wantErr: ErrBadData},
		{name: "too many results", reply: fmt.Sprintf(multicallReply, strings.Repeat(nameEntry, 3)), wantErr: ErrBadData},
		{name: "reply isn't a list", reply: stringReply, wantErr: ErrBadData},
		{name: "a struct without faultCode is not a fault", reply: structReply, wantErr: ErrBadData},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("reading request: %v", err)
					return
				}
				for _, want := range []string{
					"<methodName>system.multicall</methodName>",
					"<string>d.name</string>",
					"<string>d.complete</string>",
					"<string>" + testInfoHash + "</string>",
				} {
					assert.Contains(t, string(body), want)
				}
				_, _ = io.WriteString(w, tt.reply)
			}))
			t.Cleanup(s.Close)

			c, err := New(s.URL, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })

			got, err := c.multicallByHash(t.Context(), testInfoHash, testMethod, "d.complete=")
			switch {
			case tt.wantFault != "":
				var fault xmlrpc.FaultError
				require.ErrorAs(t, err, &fault)
				assert.Equal(t, tt.wantFault, fault.String)
				assert.Equal(t, -501, fault.Code)
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
			default:
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestMulticallEntryFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command string
		want    multicallEntry
	}{
		{"bare", testMethod, multicallEntry{MethodName: testMethod, Params: []any{testInfoHash}}},
		{"trailing equals", "d.name=", multicallEntry{MethodName: testMethod, Params: []any{testInfoHash}}},
		{"one arg", "d.custom=label", multicallEntry{MethodName: "d.custom", Params: []any{testInfoHash, "label"}}},
		{
			"comma separated args", "d.custom.set=key,value",
			multicallEntry{MethodName: "d.custom.set", Params: []any{testInfoHash, "key", "value"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, multicallEntryFor(testInfoHash, tt.command))
		})
	}
}

func TestMulticallByHashKeepsMethodNameFirst(t *testing.T) {
	t.Parallel()

	methods := slices.Repeat([]string{testMethod}, 64)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request: %v", err)
			return
		}
		assert.Equal(t, len(methods), strings.Count(string(body), "<struct><member><name>methodName</name>"),
			"every entry must lead with methodName")
		http.Error(w, "done", http.StatusInternalServerError)
	}))
	t.Cleanup(s.Close)

	c, err := New(s.URL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	_, err = c.multicallByHash(t.Context(), testInfoHash, methods...)
	require.Error(t, err)
}

func TestMulticallByHashRequiresInfoHash(t *testing.T) {
	t.Parallel()

	_, err := (&XMLRPCClient{}).multicallByHash(t.Context(), "", testMethod)
	require.ErrorIs(t, err, ErrBadData)
}

func TestBadReplyOnlyFailsItsOwnCall(t *testing.T) {
	t.Parallel()

	const (
		stringReply = `<?xml version="1.0"?><methodResponse><params><param><value><string>a name</string></value></param></params>` +
			`</methodResponse>`
		faultReply = `<?xml version="1.0"?><methodResponse><fault><value><struct>
<member><name>faultCode</name><value><i4>-501</i4></value></member>
<member><name>faultString</name><value><string>Could not find info-hash.</string></value></member>
</struct></value></fault></methodResponse>`
	)
	unsupportedReply := strings.Replace(faultReply, "-501", "-506", 1)

	tests := []struct {
		name     string
		status   int
		reply    string
		wantText string
	}{
		{name: "truncated XML", status: http.StatusOK, reply: truncatedReply},
		{
			name: "truncated fault", status: http.StatusOK, wantText: "reading body",
			reply: strings.TrimSuffix(unsupportedReply, "</struct></value></fault></methodResponse>"),
		},
		{name: "empty body", status: http.StatusOK},
		{name: "wrong type for the caller", status: http.StatusOK, reply: stringReply},
		{name: "fault", status: http.StatusOK, reply: faultReply, wantText: "Could not find info-hash."},
		{name: "non-2xx status", status: http.StatusBadGateway, reply: unsupportedReply, wantText: "502"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := testReplyClient(t, func(w http.ResponseWriter, method string) {
				if method == testBadMethod {
					w.WriteHeader(tt.status)
					_, _ = io.WriteString(w, tt.reply)
					return
				}
				assert.NoError(t, writeXMLRPC(w, testBytes))
			})

			_, err := getIntOrTimeout(t, c, testBadMethod)
			require.ErrorContains(t, err, testBadMethod)
			require.ErrorContains(t, err, tt.wantText)
			require.NotErrorIs(t, err, ErrUnsupportedMethod)
			require.NotErrorIs(t, err, ErrMethodRefused)

			got, err := getIntOrTimeout(t, c, testGoodMethod)
			require.NoError(t, err, "a bad reply must not break the next call")
			assert.Equal(t, testBytes, got)
		})
	}
}

func TestInvalidMulticallFaultCode(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		code any
	}{
		{"fractional", -506.5},
		{"numeric string", "-507"},
		{"invalid string", "unknown"},
		{"empty", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := multicallValue(map[string]any{"faultCode": tt.code, "faultString": "bad reply"})
			require.ErrorIs(t, err, ErrBadData)
			require.NotErrorIs(t, err, ErrUnsupportedMethod)
			require.NotErrorIs(t, err, ErrMethodRefused)
			var fault xmlrpc.FaultError
			require.NotErrorAs(t, err, &fault)
		})
	}
}

func TestMethodFaultsMatchSentinels(t *testing.T) {
	t.Parallel()

	const (
		fault = `<value><struct><member><name>faultCode</name><value><i8>%d</i8></value></member>` +
			`<member><name>faultString</name><value><string>%s</string></value></member></struct></value>`
		wholeReply = `<?xml version="1.0"?><methodResponse><fault>` + fault + `</fault></methodResponse>`
		entryReply = `<?xml version="1.0"?><methodResponse><params><param><value><array><data>` +
			`<value><array><data><value><i8>22</i8></value></data></array></value>` + fault +
			`</data></array></value></param></params></methodResponse>`

		// These name a method we don't call, so that finding ours in the error proves the library put it there
		unsupportedText = "method 'no.such.method' not defined"
		refusedText     = "method 'no.such.method' not allowed"
	)

	direct := func(c Client) error {
		_, err := c.Call(t.Context(), testBadMethod, "")
		return err
	}
	multicall := func(c Client) error {
		_, err := c.multicallByHash(t.Context(), testInfoHash, testGoodMethod, testBadMethod)
		return err
	}
	places := []struct {
		name       string
		reply      string
		call       func(Client) error
		wantMethod string
	}{
		{"direct call", wholeReply, direct, testBadMethod},
		{"multicall entry", entryReply, multicall, testBadMethod},
		{"multicall itself", wholeReply, multicall, "system.multicall"},
	}

	tests := []struct {
		name            string
		fault           xmlrpc.FaultError
		wantUnsupported bool
		wantRefused     bool
	}{
		{name: "unsupported", fault: xmlrpc.FaultError{Code: -506, String: unsupportedText}, wantUnsupported: true},
		{name: "refused", fault: xmlrpc.FaultError{Code: -507, String: refusedText}, wantRefused: true},
		{name: "other code with unsupported text", fault: xmlrpc.FaultError{Code: -500, String: unsupportedText}},
		{name: "other code with refused text", fault: xmlrpc.FaultError{Code: -501, String: refusedText}},
	}

	for _, tt := range tests {
		for _, p := range places {
			t.Run(tt.name+"/"+p.name, func(t *testing.T) {
				t.Parallel()

				c := testReplyClient(t, func(w http.ResponseWriter, _ string) {
					_, _ = fmt.Fprintf(w, p.reply, tt.fault.Code, tt.fault.String)
				})

				err := p.call(c)
				var got xmlrpc.FaultError
				require.ErrorAs(t, err, &got)
				assert.Equal(t, tt.fault, got)
				require.ErrorContains(t, err, p.wantMethod)
				require.ErrorContains(t, err, tt.fault.String)
				assert.Equal(t, tt.wantUnsupported, errors.Is(err, ErrUnsupportedMethod), "ErrUnsupportedMethod match")
				assert.Equal(t, tt.wantRefused, errors.Is(err, ErrMethodRefused), "ErrMethodRefused match")
			})
		}
	}
}

func TestTimeoutDoesNotMatchSentinels(t *testing.T) {
	t.Parallel()

	c, err := New("http://rtorrent.test", roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, os.ErrDeadlineExceeded
	}))
	require.NoError(t, err)

	_, err = c.Call(t.Context(), testBadMethod, "")
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	require.NotErrorIs(t, err, ErrUnsupportedMethod)
	require.NotErrorIs(t, err, ErrMethodRefused)
}

func TestBadReplyDoesNotFailCallInFlight(t *testing.T) {
	t.Parallel()

	badStarted, goodArrived, badReturned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	// The test's context ends before its cleanups run, so a failed test can't leave a handler blocking the server's Close
	wait := func(ch <-chan struct{}) {
		select {
		case <-ch:
		case <-t.Context().Done():
		}
	}

	c := testReplyClient(t, func(w http.ResponseWriter, method string) {
		if method == testBadMethod {
			// We send the headers early because the client doesn't start another request until it has them
			w.(http.Flusher).Flush()
			close(badStarted)
			wait(goodArrived)
			_, _ = io.WriteString(w, truncatedReply)
			return
		}
		close(goodArrived)
		wait(badReturned)
		assert.NoError(t, writeXMLRPC(w, testBytes))
	})

	goodDone := make(chan struct{})
	var got int
	var goodErr error
	go func() {
		defer close(goodDone)
		wait(badStarted)
		got, goodErr = getIntOrTimeout(t, c, testGoodMethod)
	}()

	_, err := getIntOrTimeout(t, c, testBadMethod)
	close(badReturned)
	<-goodDone

	require.ErrorContains(t, err, testBadMethod)
	require.NoError(t, goodErr, "a bad reply must not fail a call that's in flight")
	assert.Equal(t, testBytes, got)
}

func TestCookiesAreKeptBetweenCalls(t *testing.T) {
	t.Parallel()

	var got []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Cookie"))
		w.Header().Set("Set-Cookie", "session=abc")
		assert.NoError(t, writeXMLRPC(w, testBytes))
	}))
	t.Cleanup(s.Close)

	c, err := New(s.URL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	for range 2 {
		_, err = c.getInt(t.Context(), testGoodMethod, "")
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"", "session=abc"}, got)
}

func TestCloseCancelsPendingCalls(t *testing.T) {
	t.Parallel()

	started := make(chan struct{}, 2)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.(http.Flusher).Flush()
		started <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
	}))
	t.Cleanup(s.Close)
	c, err := NewWithTimeout(s.URL, nil, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	results := make(chan error, 3)
	for range cap(results) {
		go func() {
			_, err := c.Call(t.Context(), testGoodMethod)
			results <- err
		}()
	}
	for range cap(started) {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("waiting for requests to reach the server")
		}
	}
	require.NoError(t, c.Close())
	for range cap(results) {
		select {
		case err := <-results:
			require.ErrorIs(t, err, rpc.ErrShutdown)
		case <-time.After(2 * time.Second):
			t.Fatal("Close left a call blocked")
		}
	}
}

func TestCallTimeout(t *testing.T) {
	t.Parallel()

	_, err := NewWithTimeout("http://rtorrent.test", nil, -time.Second)
	require.Error(t, err)
	c, err := NewWithTimeout("http://rtorrent.test", roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}), 50*time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	_, err = getIntOrTimeout(t, c, testGoodMethod)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	client := c.(*XMLRPCClient)
	client.sending <- struct{}{}
	_, err = getIntOrTimeout(t, c, testGoodMethod)
	<-client.sending
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestClosedClientReturnsErrShutdown(t *testing.T) {
	t.Parallel()

	c := testReplyClient(t, func(w http.ResponseWriter, _ string) {
		assert.NoError(t, writeXMLRPC(w, testBytes))
	})
	require.NoError(t, c.Close())

	_, err := getIntOrTimeout(t, c, testGoodMethod)
	require.ErrorIs(t, err, rpc.ErrShutdown)
	require.ErrorIs(t, c.Close(), rpc.ErrShutdown)
}

func TestQueuedCallsReadOneReplyAtATime(t *testing.T) {
	t.Parallel()

	const calls = 10
	sent, reading, release := make(chan struct{}, calls), make(chan struct{}, calls), make(chan struct{})
	c, err := New("http://rtorrent.test", roundTripperFunc(func(*http.Request) (*http.Response, error) {
		sent <- struct{}{}
		body, w := io.Pipe()
		go func() {
			assert.NoError(t, writeXMLRPC(w, testBytes))
			reading <- struct{}{}
			<-release
			_ = w.Close()
		}()
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	}))
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range calls {
		wg.Go(func() {
			_, err := getIntOrTimeout(t, c, testGoodMethod)
			assert.NoError(t, err)
		})
	}

	assert.Eventually(t, func() bool { return len(reading) >= 1 && len(sent) >= 2 }, 2*time.Second, time.Millisecond,
		"the next request must go out while the first reply is being read")
	// Nothing signals that the other calls are stuck, so we give them a moment to do something they shouldn't
	assert.Never(t, func() bool { return len(reading) > 1 || len(sent) > 2 }, 100*time.Millisecond, time.Millisecond,
		"only one reply may be read at a time, with one more request behind it")
	close(release)
	wg.Wait()
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// testClient stands up an XML-RPC server that asserts the request matches method and wantParams, then replies with out.
// The returned Client is closed along with the server when the test finishes.
func testClient(t *testing.T, method string, wantParams []string, out any) Client {
	t.Helper()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// IMPORTANT: this runs on the server's goroutine, so t.Fatalf would Goexit the handler rather than the
		// test, hanging the client on a torn-off response. Only t.Errorf is safe here.
		var xr xmlrpcRequest
		if err := xml.NewDecoder(r.Body).Decode(&xr); err != nil {
			t.Errorf("failed to decode XML-RPC body: %v", err)
			return
		}

		if xr.MethodName != method {
			t.Errorf("unexpected XML-RPC method name:\n- want: %q\n-  got: %q", method, xr.MethodName)
			return
		}

		params := make([]string, 0, len(xr.Params.Param))
		for _, p := range xr.Params.Param {
			params = append(params, p.Value.String)
		}

		if !slices.Equal(wantParams, params) {
			t.Errorf("unexpected XML-RPC parameters:\n- want: %v\n-  got: %v", wantParams, params)
			return
		}

		if err := writeXMLRPC(w, out); err != nil {
			t.Errorf("unexpected error encoding XML-RPC response: %v", err)
		}
	}))

	c, err := New(s.URL, nil)
	require.NoError(t, err, "failed to create Client")

	t.Cleanup(func() {
		assert.NoError(t, c.Close(), "failed to clean up Client")
		s.Close()
	})

	return c
}

// testReplyClient stands up a server that hands each request's method to reply, for tests that need control of the raw reply
func testReplyClient(t *testing.T, reply func(w http.ResponseWriter, method string)) Client {
	t.Helper()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var xr xmlrpcRequest
		if err := xml.NewDecoder(r.Body).Decode(&xr); err != nil {
			t.Errorf("failed to decode XML-RPC body: %v", err)
			return
		}
		reply(w, xr.MethodName)
	}))
	t.Cleanup(s.Close)

	c, err := New(s.URL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	return c
}

// getIntOrTimeout gives up on a stuck call, because a broken client can block forever rather than return an error
func getIntOrTimeout(t *testing.T, c Client, method string) (int, error) {
	t.Helper()
	type result struct {
		v   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := c.getInt(t.Context(), method, "")
		done <- result{v, err}
	}()

	select {
	case r := <-done:
		return r.v, r.err
	case <-time.After(5 * time.Second):
		return 0, errors.New("timed out waiting for the call to return")
	}
}

// XML-RPC helper routines and structures

func writeXMLRPC(w io.Writer, out any) error {
	var value xmlrpcValue

	switch out := out.(type) {
	case int:
		value.Int = out
	case string:
		value.String = out
	case []string:
		value.Array = new(xmlrpcArray)
		value.Array.Data.Value = make([]xmlrpcArrayData, len(out))

		for i, s := range out {
			value.Array.Data.Value[i].String = s
		}
	}

	var xw xmlrpcResponse
	xw.Params.Param = []xmlrpcParam{{Value: value}}

	return xml.NewEncoder(w).Encode(xw)
}

type xmlrpcRequest struct {
	XMLName    xml.Name `xml:"methodCall"`
	MethodName string   `xml:"methodName"`

	Params xmlrpcParams `xml:"params"`
}

type xmlrpcResponse struct {
	XMLName xml.Name `xml:"methodResponse"`

	Params xmlrpcParams `xml:"params"`
}

// xmlrpcParams wraps the repeated <param> children so we capture every argument. Hanging the slice off <params>
// directly matches only the one <params> element and silently drops all but the last argument.
type xmlrpcParams struct {
	Param []xmlrpcParam `xml:"param"`
}

type xmlrpcParam struct {
	Value xmlrpcValue `xml:"value"`
}

type xmlrpcValue struct {
	Array  *xmlrpcArray `xml:"array,omitempty"`
	Int    int          `xml:"i8,omitempty"`
	String string       `xml:"string,omitempty"`
}

type xmlrpcArray struct {
	Data struct {
		Value []xmlrpcArrayData `xml:"value"`
	} `xml:"data"`
}

type xmlrpcArrayData struct {
	String string `xml:"string"`
}

func TestCall(t *testing.T) {
	t.Parallel()

	const reply = `<?xml version="1.0"?><methodResponse><params><param><value><i8>0</i8></value></param></params>` +
		`</methodResponse>`

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request: %v", err)
			return
		}
		for _, want := range []string{
			"<methodName>load.raw</methodName>",
			"<value><string></string></value>",
			"<value><base64>ZDQ6aW5mb2RlZQ==</base64></value>",
			"<value><int>1024</int></value>",
		} {
			assert.Contains(t, string(body), want)
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(s.Close)

	c, err := New(s.URL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	got, err := c.Call(t.Context(), "load.raw", "", []byte("d4:infodee"), 1024)
	require.NoError(t, err)
	assert.Equal(t, int64(0), got)
}

func TestCanceledContextSendsNothing(t *testing.T) {
	t.Parallel()

	c, err := New("http://rtorrent.test", roundTripperFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a canceled call must not send a request")
		return nil, errors.New("unexpected request")
	}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// The send slot is free, so select could pick it over the done context on any given try
	for range 100 {
		_, err = c.Call(ctx, testGoodMethod)
		require.ErrorIs(t, err, context.Canceled)
	}
}

func TestCancelOnlyFailsItsOwnCall(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	c := testReplyClient(t, func(w http.ResponseWriter, method string) {
		if method == testBadMethod {
			w.(http.Flusher).Flush()
			close(started)
			<-t.Context().Done()
			return
		}
		assert.NoError(t, writeXMLRPC(w, testBytes))
	})

	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		_, err := c.Call(ctx, testBadMethod)
		result <- err
	}()

	<-started
	cancel()
	select {
	case err := <-result:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("cancel left a call blocked")
	}

	got, err := getIntOrTimeout(t, c, testGoodMethod)
	require.NoError(t, err)
	assert.Equal(t, testBytes, got)
}

func TestContextBoundsQueuedCalls(t *testing.T) {
	t.Parallel()

	c, err := New("http://rtorrent.test", roundTripperFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a queued call must not send a request")
		return nil, errors.New("unexpected request")
	}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	c.(*XMLRPCClient).sending <- struct{}{}

	// A deadline shorter than the client's one-minute timeout has to win
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = c.Call(ctx, testGoodMethod)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
