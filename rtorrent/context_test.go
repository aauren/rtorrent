package rtorrent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const nameQuery = testMethod + "="

type ctxKey struct{}

var errTransport = errors.New("transport reached")

type contextCall struct {
	name string
	call func(context.Context, Client) error
}

// contextCalls has one entry per method that talks to rTorrent, named "Type.Method"
func contextCalls() []contextCall {
	ds := func(c Client) *DownloadService { return &DownloadService{C: c} }
	ss := func(c Client) *SystemService { return &SystemService{C: c} }
	errOnly := func(_ any, err error) error { return err }

	return []contextCall{
		{"Client.DownloadTotal", func(ctx context.Context, c Client) error { return errOnly(c.DownloadTotal(ctx)) }},
		{"Client.UploadTotal", func(ctx context.Context, c Client) error { return errOnly(c.UploadTotal(ctx)) }},
		{"Client.DownloadRate", func(ctx context.Context, c Client) error { return errOnly(c.DownloadRate(ctx)) }},
		{"Client.UploadRate", func(ctx context.Context, c Client) error { return errOnly(c.UploadRate(ctx)) }},
		{"Client.Call", func(ctx context.Context, c Client) error { return errOnly(c.Call(ctx, testMethod)) }},

		{"DownloadService.All", func(ctx context.Context, c Client) error { return errOnly(ds(c).All(ctx)) }},
		{"DownloadService.Started", func(ctx context.Context, c Client) error { return errOnly(ds(c).Started(ctx)) }},
		{"DownloadService.Stopped", func(ctx context.Context, c Client) error { return errOnly(ds(c).Stopped(ctx)) }},
		{"DownloadService.Complete", func(ctx context.Context, c Client) error { return errOnly(ds(c).Complete(ctx)) }},
		{"DownloadService.Incomplete", func(ctx context.Context, c Client) error { return errOnly(ds(c).Incomplete(ctx)) }},
		{"DownloadService.Hashing", func(ctx context.Context, c Client) error { return errOnly(ds(c).Hashing(ctx)) }},
		{"DownloadService.Seeding", func(ctx context.Context, c Client) error { return errOnly(ds(c).Seeding(ctx)) }},
		{"DownloadService.Leeching", func(ctx context.Context, c Client) error { return errOnly(ds(c).Leeching(ctx)) }},
		{"DownloadService.Active", func(ctx context.Context, c Client) error { return errOnly(ds(c).Active(ctx)) }},
		{"DownloadService.ViewSize", func(ctx context.Context, c Client) error { return errOnly(ds(c).ViewSize(ctx, "main")) }},
		{"DownloadService.ViewSizes", func(ctx context.Context, c Client) error { return errOnly(ds(c).ViewSizes(ctx, "main", "default")) }},
		{"DownloadService.DownloadWithDetails", func(ctx context.Context, c Client) error {
			return errOnly(ds(c).DownloadWithDetails(ctx, []string{nameQuery}))
		}},
		{"DownloadService.DownloadDetails", func(ctx context.Context, c Client) error {
			return errOnly(ds(c).DownloadDetails(ctx, testInfoHash, []string{nameQuery}))
		}},
		{"DownloadService.Start", func(ctx context.Context, c Client) error { return ds(c).Start(ctx, testInfoHash) }},
		{"DownloadService.Stop", func(ctx context.Context, c Client) error { return ds(c).Stop(ctx, testInfoHash) }},
		{"DownloadService.Open", func(ctx context.Context, c Client) error { return ds(c).Open(ctx, testInfoHash) }},
		{"DownloadService.Close", func(ctx context.Context, c Client) error { return ds(c).Close(ctx, testInfoHash) }},
		{"DownloadService.Erase", func(ctx context.Context, c Client) error { return ds(c).Erase(ctx, testInfoHash) }},
		{"DownloadService.CheckHash", func(ctx context.Context, c Client) error { return ds(c).CheckHash(ctx, testInfoHash) }},
		{"DownloadService.SetDirectory", func(ctx context.Context, c Client) error { return ds(c).SetDirectory(ctx, testInfoHash, "/data") }},
		{"DownloadService.SetMessage", func(ctx context.Context, c Client) error { return ds(c).SetMessage(ctx, testInfoHash, "hi") }},
		{"DownloadService.SetCustom1", func(ctx context.Context, c Client) error { return ds(c).SetCustom1(ctx, testInfoHash, "tv") }},
		{"DownloadService.SetPriority", func(ctx context.Context, c Client) error {
			return ds(c).SetPriority(ctx, testInfoHash, PriorityHigh)
		}},
		{"DownloadService.UpdatePriorities", func(ctx context.Context, c Client) error { return ds(c).UpdatePriorities(ctx, testInfoHash) }},
		{"DownloadService.LoadRaw", func(ctx context.Context, c Client) error { return ds(c).LoadRaw(ctx, []byte("d4:infodee"), false) }},
		{"DownloadService.BaseFilename", func(ctx context.Context, c Client) error { return errOnly(ds(c).BaseFilename(ctx, testInfoHash)) }},
		{"DownloadService.DownloadRate", func(ctx context.Context, c Client) error { return errOnly(ds(c).DownloadRate(ctx, testInfoHash)) }},
		{"DownloadService.DownloadTotal", func(ctx context.Context, c Client) error { return errOnly(ds(c).DownloadTotal(ctx, testInfoHash)) }},
		{"DownloadService.UploadRate", func(ctx context.Context, c Client) error { return errOnly(ds(c).UploadRate(ctx, testInfoHash)) }},
		{"DownloadService.UploadTotal", func(ctx context.Context, c Client) error { return errOnly(ds(c).UploadTotal(ctx, testInfoHash)) }},

		{"FileService.FilesWithDetails", func(ctx context.Context, c Client) error {
			return errOnly((&FileService{C: c}).FilesWithDetails(ctx, testInfoHash, []string{"f.path="}))
		}},
		{"FileService.SetPriority", func(ctx context.Context, c Client) error {
			return (&FileService{C: c}).SetPriority(ctx, testInfoHash, 0, FilePriorityHigh)
		}},
		{"PeerService.PeersWithDetails", func(ctx context.Context, c Client) error {
			return errOnly((&PeerService{C: c}).PeersWithDetails(ctx, testInfoHash, []string{"p.address="}))
		}},
		{"TrackerService.TrackerWithDetails", func(ctx context.Context, c Client) error {
			return errOnly((&TrackerService{C: c}).TrackerWithDetails(ctx, NewTrackerNoIndex(testInfoHash), []TrackerField{FieldURL}))
		}},

		{"SystemService.ClientVersion", func(ctx context.Context, c Client) error { return errOnly(ss(c).ClientVersion(ctx)) }},
		{"SystemService.LibraryVersion", func(ctx context.Context, c Client) error { return errOnly(ss(c).LibraryVersion(ctx)) }},
		{"SystemService.DefaultDirectory", func(ctx context.Context, c Client) error { return errOnly(ss(c).DefaultDirectory(ctx)) }},
		{"SystemService.GlobalDownloadLimit", func(ctx context.Context, c Client) error { return errOnly(ss(c).GlobalDownloadLimit(ctx)) }},
		{"SystemService.GlobalUploadLimit", func(ctx context.Context, c Client) error { return errOnly(ss(c).GlobalUploadLimit(ctx)) }},
		{"SystemService.SetGlobalDownloadLimit", func(ctx context.Context, c Client) error { return ss(c).SetGlobalDownloadLimit(ctx, 0) }},
		{"SystemService.SetGlobalUploadLimit", func(ctx context.Context, c Client) error { return ss(c).SetGlobalUploadLimit(ctx, 0) }},
	}
}

// A new method that talks to rTorrent has to take a context and be listed in contextCalls, or this fails
func TestContextCallsCoverEveryMethod(t *testing.T) {
	t.Parallel()

	var want []string
	for name, typ := range map[string]reflect.Type{
		"Client":          reflect.TypeFor[*XMLRPCClient](),
		"DownloadService": reflect.TypeFor[*DownloadService](),
		"FileService":     reflect.TypeFor[*FileService](),
		"PeerService":     reflect.TypeFor[*PeerService](),
		"SystemService":   reflect.TypeFor[*SystemService](),
		"TrackerService":  reflect.TypeFor[*TrackerService](),
	} {
		for m := range typ.Methods() {
			// Close on the client does no I/O of its own
			if name == "Client" && m.Name == "Close" {
				continue
			}
			want = append(want, name+"."+m.Name)
			require.Greater(t, m.Type.NumIn(), 1, "%s.%s", name, m.Name)
			assert.Equal(t, reflect.TypeFor[context.Context](), m.Type.In(1), "%s.%s must take a context first", name, m.Name)
		}
	}

	var got []string
	for _, cc := range contextCalls() {
		got = append(got, cc.name)
	}
	assert.ElementsMatch(t, want, got)
}

func TestEveryMethodSendsTheCallersContext(t *testing.T) {
	t.Parallel()

	for _, cc := range contextCalls() {
		t.Run(cc.name, func(t *testing.T) {
			t.Parallel()

			var got any
			c, err := New("http://rtorrent.test", roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				got = r.Context().Value(ctxKey{})
				return nil, errTransport
			}))
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })

			err = cc.call(context.WithValue(t.Context(), ctxKey{}, cc.name), c)
			require.ErrorIs(t, err, errTransport)
			assert.Equal(t, cc.name, got)
		})
	}
}

func TestEveryMethodHonorsCancellation(t *testing.T) {
	t.Parallel()

	for _, cc := range contextCalls() {
		t.Run(cc.name, func(t *testing.T) {
			t.Parallel()

			c, err := New("http://rtorrent.test", roundTripperFunc(func(*http.Request) (*http.Response, error) {
				t.Error("a canceled call must not send a request")
				return nil, errTransport
			}))
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			require.ErrorIs(t, cc.call(ctx, c), context.Canceled)
		})
	}
}

// callAsync runs a Call in the background so that a test can cancel it and give up if it stays stuck
func callAsync(ctx context.Context, c Client) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(ctx, testMethod)
		done <- err
	}()
	return done
}

func waitFor[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting")
		panic("unreachable")
	}
}

// closeTracker is a reply body that reports being closed
type closeTracker struct {
	io.Reader
	closed chan struct{}
}

func (b *closeTracker) Close() error {
	close(b.closed)
	return nil
}

func TestCancelWhileWaitingToReadClosesTheReply(t *testing.T) {
	t.Parallel()

	body := &closeTracker{closed: make(chan struct{})}
	sent := make(chan struct{})
	c, err := New("http://rtorrent.test", roundTripperFunc(func(*http.Request) (*http.Response, error) {
		close(sent)
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	client := c.(*XMLRPCClient)
	client.reading <- struct{}{}

	ctx, cancel := context.WithCancel(t.Context())
	done := callAsync(ctx, c)
	waitFor(t, sent)
	cancel()

	require.ErrorIs(t, waitFor(t, done), context.Canceled)
	waitFor(t, body.closed)
	assert.Empty(t, client.sending, "the send slot must be released")
	assert.Len(t, client.reading, 1, "we never owned the read slot, so we mustn't release it")
}

func TestCancelWhileReadingReleasesBothSlots(t *testing.T) {
	t.Parallel()

	reading := make(chan struct{})
	c, err := New("http://rtorrent.test", roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		body, w := io.Pipe()
		context.AfterFunc(r.Context(), func() { _ = w.CloseWithError(r.Context().Err()) })
		go func() {
			// A pipe write only returns once it's been read, so this tells us that the client is in the body
			_, _ = w.Write([]byte("<?xml"))
			close(reading)
		}()
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	done := callAsync(ctx, c)
	waitFor(t, reading)
	cancel()

	require.ErrorIs(t, waitFor(t, done), context.Canceled)
	client := c.(*XMLRPCClient)
	assert.Empty(t, client.sending)
	assert.Empty(t, client.reading)
}

func TestWhicheverDeadlineEndsFirstWins(t *testing.T) {
	t.Parallel()

	blocking := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	errMine := errors.New("my own cause")

	tests := []struct {
		name          string
		clientTimeout time.Duration
		ctxTimeout    time.Duration
		want          error
	}{
		{"client timeout first", 50 * time.Millisecond, time.Hour, context.DeadlineExceeded},
		{"context first", time.Hour, 50 * time.Millisecond, errMine},
		{"no client timeout", 0, 50 * time.Millisecond, errMine},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := NewWithTimeout("http://rtorrent.test", blocking, tt.clientTimeout)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })

			ctx, cancel := context.WithTimeoutCause(t.Context(), tt.ctxTimeout, errMine)
			defer cancel()
			require.ErrorIs(t, waitFor(t, callAsync(ctx, c)), tt.want)
		})
	}
}
