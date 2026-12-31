package rtorrent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/kolo/xmlrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	testName   = "a name"
	testMethod = "d.name"
)

var (
	testInfoHash  = strings.Repeat("A", 40)
	testDownloads = []string{strings.Repeat("A", 40), strings.Repeat("B", 40), strings.Repeat("C", 40)}
)

func TestDownloadServiceLists(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		filter string
		call   func(*DownloadService, context.Context) ([]string, error)
	}{
		{"all", "", (*DownloadService).All},
		{"started", "started", (*DownloadService).Started},
		{"stopped", "stopped", (*DownloadService).Stopped},
		{"complete", "complete", (*DownloadService).Complete},
		{"incomplete", "incomplete", (*DownloadService).Incomplete},
		{"hashing", "hashing", (*DownloadService).Hashing},
		{"seeding", "seeding", (*DownloadService).Seeding},
		{"leeching", "leeching", (*DownloadService).Leeching},
		{"active", "active", (*DownloadService).Active},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Every download_list call leads with an empty string, with the filter appended only when there is one
			wantParams := []string{""}
			if tt.filter != "" {
				wantParams = append(wantParams, tt.filter)
			}

			ds := &DownloadService{C: testClient(t, downloadList, wantParams, testDownloads)}

			got, err := tt.call(ds, t.Context())
			require.NoError(t, err)
			assert.Equal(t, testDownloads, got)
		})
	}
}

func TestDownloadServiceViewSize(t *testing.T) {
	t.Parallel()

	const customView = "my_view"

	ds := &DownloadService{C: testClient(t, "view.size", []string{"", customView}, 22)}

	got, err := ds.ViewSize(t.Context(), customView)
	require.NoError(t, err)
	assert.Equal(t, 22, got)
}

func TestDownloadServiceViewSizeReplyTypes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   string
		want    int
		wantErr error
	}{
		{name: "empty view", value: "<i8>0</i8>", want: 0},
		{name: "negative", value: "<i8>-1</i8>", wantErr: ErrBadData},
		{name: "i4", value: "<i4>22</i4>", want: 22},
		{name: "string of digits", value: "<string>22</string>", wantErr: ErrBadData},
		{name: "double", value: "<double>22.0</double>", wantErr: ErrBadData},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// We write the reply by hand because writeXMLRPC leaves out a zero
			ds := &DownloadService{C: testReplyClient(t, func(w http.ResponseWriter, _ string) {
				_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><methodResponse><params><param><value>%s</value></param></params></methodResponse>`,
					tt.value)
			})}

			got, err := ds.ViewSize(t.Context(), "default")
			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestViewCountIntRange(t *testing.T) {
	t.Parallel()

	const large int64 = 1 << 32
	got, err := viewCount(large)
	if strconv.IntSize == 32 {
		require.ErrorIs(t, err, ErrBadData)
		return
	}
	require.NoError(t, err)
	assert.Equal(t, large, int64(got))
}

func TestDownloadServiceViewSizePassesOnFaults(t *testing.T) {
	t.Parallel()

	ds := &DownloadService{C: testReplyClient(t, func(w http.ResponseWriter, _ string) {
		_, _ = io.WriteString(w, `<?xml version="1.0"?><methodResponse><fault><value><struct>
<member><name>faultCode</name><value><i8>-506</i8></value></member>
<member><name>faultString</name><value><string>method 'view.size' not defined</string></value></member>
</struct></value></fault></methodResponse>`)
	})}

	_, err := ds.ViewSize(t.Context(), "default")
	require.ErrorIs(t, err, ErrUnsupportedMethod)
	require.NotErrorIs(t, err, ErrBadData)
	var fault xmlrpc.FaultError
	require.ErrorAs(t, err, &fault)
	assert.Equal(t, -506, fault.Code)
	assert.ErrorContains(t, err, `view.size of view "default": `)
}

// multicallReply wraps raw system.multicall results, because writeXMLRPC can't nest them and leaves out a zero
const multicallReply = `<?xml version="1.0"?><methodResponse><params><param><value><array><data>%s</data></array></value></param></params>` +
	`</methodResponse>`

func TestDownloadServiceViewSizes(t *testing.T) {
	t.Parallel()

	const (
		// Newer rTorrent parsers need methodName before params, so we pin the order of the members too
		wantEntry = `<value><struct><member><name>methodName</name><value><string>view.size</string></value></member>` +
			`<member><name>params</name><value><array><data><value><string></string></value><value><string>%s</string></value>` +
			`</data></array></value></member></struct></value>`
		sizeEntry = `<value><array><data><value><i8>%d</i8></value></data></array></value>`
	)

	// The comma is there because multicallEntryFor would split a view's name on it
	views := []string{"other_view", "my,view", "default"}
	sizes := []int{13, 0, 22}
	var wantEntries, entries strings.Builder
	for i, view := range views {
		fmt.Fprintf(&wantEntries, wantEntry, view)
		fmt.Fprintf(&entries, sizeEntry, sizes[i])
	}

	var requests []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request: %v", err)
			return
		}
		requests = append(requests, string(body))
		_, _ = fmt.Fprintf(w, multicallReply, entries.String())
	}))
	t.Cleanup(s.Close)

	c, err := New(s.URL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	got, err := (&DownloadService{C: c}).ViewSizes(t.Context(), views...)
	require.NoError(t, err)
	assert.Equal(t, sizes, got)
	require.Len(t, requests, 1)
	assert.Contains(t, requests[0], `<methodName>system.multicall</methodName><params><param><value><array><data>`+
		wantEntries.String()+`</data></array></value></param></params>`)
}

func TestDownloadServiceViewSizesFailures(t *testing.T) {
	t.Parallel()

	const (
		badView    = "my_view"
		size       = `<value><array><data><value><i8>22</i8></value></data></array></value>`
		stringSize = `<value><array><data><value><string>22</string></value></data></array></value>`
		faultValue = `<value><struct><member><name>faultCode</name><value><i8>%d</i8></value></member>` +
			`<member><name>faultString</name><value><string>not today</string></value></member></struct></value>`
	)

	tests := []struct {
		name     string
		reply    string
		wantErr  error
		wantCode int
		wantText string
	}{
		{
			name: "fault on one view", reply: fmt.Sprintf(multicallReply, size+fmt.Sprintf(faultValue, -507)),
			wantErr: ErrMethodRefused, wantCode: -507, wantText: badView,
		},
		{
			name: "fault on the multicall", reply: `<?xml version="1.0"?><methodResponse><fault>` + fmt.Sprintf(faultValue, -506) + `</fault></methodResponse>`,
			wantErr: ErrUnsupportedMethod, wantCode: -506, wantText: "system.multicall",
		},
		{name: "too few results", reply: fmt.Sprintf(multicallReply, size), wantErr: ErrBadData},
		{name: "too many results", reply: fmt.Sprintf(multicallReply, size+size+size), wantErr: ErrBadData},
		{
			name: "reply isn't a list", reply: `<?xml version="1.0"?><methodResponse><params><param><value><string>nope</string></value></param></params></methodResponse>`,
			wantErr: ErrBadData, wantText: "instead of a list",
		},
		{
			name: "empty result", reply: fmt.Sprintf(multicallReply, size+`<value><array><data></data></array></value>`),
			wantErr: ErrBadData, wantText: badView,
		},
		{name: "size isn't an integer", reply: fmt.Sprintf(multicallReply, size+stringSize), wantErr: ErrBadData, wantText: badView},
		{
			name: "negative size", reply: fmt.Sprintf(multicallReply, size+strings.Replace(size, "22", "-1", 1)),
			wantErr: ErrBadData, wantText: badView,
		},
		{
			name: "bad size before a fault", reply: fmt.Sprintf(multicallReply, stringSize+fmt.Sprintf(faultValue, -506)),
			wantErr: ErrBadData, wantText: `view "default"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ds := &DownloadService{C: testReplyClient(t, func(w http.ResponseWriter, _ string) {
				_, _ = io.WriteString(w, tt.reply)
			})}

			got, err := ds.ViewSizes(t.Context(), "default", badView)
			assert.Nil(t, got, "partial results must not be returned")
			require.ErrorIs(t, err, tt.wantErr)
			require.ErrorContains(t, err, tt.wantText)
			if tt.wantCode != 0 {
				var fault xmlrpc.FaultError
				require.ErrorAs(t, err, &fault)
				assert.Equal(t, tt.wantCode, fault.Code)
				require.NotErrorIs(t, err, ErrBadData)
			}
		})
	}
}

func TestDownloadServiceViewSizesWithoutViews(t *testing.T) {
	t.Parallel()

	// The mock fails the test on any call, so this also proves that we don't make a request
	ds := &DownloadService{C: NewMockClient(gomock.NewController(t))}

	got, err := ds.ViewSizes(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []int{}, got)
}

func TestDownloadServiceCountersByInfoHash(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		call   func(*DownloadService, context.Context, string) (int, error)
	}{
		{"download rate", "d.down.rate", (*DownloadService).DownloadRate},
		{"download total", "d.down.total", (*DownloadService).DownloadTotal},
		{"upload rate", "d.up.rate", (*DownloadService).UploadRate},
		{"upload total", "d.up.total", (*DownloadService).UploadTotal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ds := &DownloadService{C: testClient(t, tt.method, []string{testInfoHash}, testBytes)}

			got, err := tt.call(ds, t.Context(), testInfoHash)
			require.NoError(t, err)
			assert.Equal(t, testBytes, got)
		})
	}
}

func TestDownloadServiceBaseFilename(t *testing.T) {
	t.Parallel()

	const wantName = "foobar"

	ds := &DownloadService{C: testClient(t, "d.base_filename", []string{testInfoHash}, wantName)}

	got, err := ds.BaseFilename(t.Context(), testInfoHash)
	require.NoError(t, err)
	assert.Equal(t, wantName, got)
}

func TestDownloadServiceCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		method     string
		wantParams []string
		call       func(*DownloadService, context.Context) error
	}{
		{"start", "d.start", []string{testInfoHash}, func(s *DownloadService, ctx context.Context) error { return s.Start(ctx, testInfoHash) }},
		{"stop", "d.stop", []string{testInfoHash}, func(s *DownloadService, ctx context.Context) error { return s.Stop(ctx, testInfoHash) }},
		{"open", "d.open", []string{testInfoHash}, func(s *DownloadService, ctx context.Context) error { return s.Open(ctx, testInfoHash) }},
		{"close", "d.close", []string{testInfoHash}, func(s *DownloadService, ctx context.Context) error { return s.Close(ctx, testInfoHash) }},
		{"erase", "d.erase", []string{testInfoHash}, func(s *DownloadService, ctx context.Context) error { return s.Erase(ctx, testInfoHash) }},
		{"check hash", "d.check_hash", []string{testInfoHash}, func(s *DownloadService, ctx context.Context) error { return s.CheckHash(ctx, testInfoHash) }},
		{
			"set directory", "d.directory.set", []string{testInfoHash, "/data/label"},
			func(s *DownloadService, ctx context.Context) error {
				return s.SetDirectory(ctx, testInfoHash, "/data/label")
			},
		},
		{
			"set message", "d.message.set", []string{testInfoHash, "hi"},
			func(s *DownloadService, ctx context.Context) error { return s.SetMessage(ctx, testInfoHash, "hi") },
		},
		{
			"set custom1", "d.custom1.set", []string{testInfoHash, "tv"},
			func(s *DownloadService, ctx context.Context) error { return s.SetCustom1(ctx, testInfoHash, "tv") },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ds := &DownloadService{C: testClient(t, tt.method, tt.wantParams, 0)}
			require.NoError(t, tt.call(ds, t.Context()))
		})
	}
}

func TestDownloadServiceCommandsRequireInfoHash(t *testing.T) {
	t.Parallel()

	ds := &DownloadService{C: &XMLRPCClient{}}
	require.ErrorIs(t, ds.Erase(t.Context(), ""), ErrBadData)
	require.ErrorIs(t, ds.SetDirectory(t.Context(), "", "/tmp"), ErrBadData)
}

func TestDownloadServiceDetails(t *testing.T) {
	t.Parallel()

	mockClient := NewMockClient(gomock.NewController(t))
	ds := &DownloadService{C: mockClient}

	mockClient.EXPECT().multicallByHash(gomock.Any(), testInfoHash, testMethod, "d.complete=").Return([]any{testName, int64(1)}, nil)

	got, err := ds.DownloadDetails(t.Context(), testInfoHash, []string{testMethod, "d.complete="})
	require.NoError(t, err)
	assert.Equal(t, []any{testName, int64(1)}, got)
}

func TestDownloadServiceWithDetails(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockClient := NewMockClient(ctrl)
	ds := &DownloadService{C: mockClient}

	// DownloadWithDetails always prepends "default" to the caller's commands
	mockClient.EXPECT().getSliceSlice(gomock.Any(), downloadListMultiCall, "default", "d.name=").
		Return([][]any{{testName}}, nil)

	got, err := ds.DownloadWithDetails(t.Context(), []string{"d.name="})
	require.NoError(t, err)
	assert.Equal(t, [][]any{{testName}}, got)
}

func TestDownloadServiceSetPriority(t *testing.T) {
	t.Parallel()

	mockClient := NewMockClient(gomock.NewController(t))
	ds := &DownloadService{C: mockClient}

	mockClient.EXPECT().Call(gomock.Any(), "d.priority.set", testInfoHash, int(PriorityHigh)).Return(int64(0), nil)

	require.NoError(t, ds.SetPriority(t.Context(), testInfoHash, PriorityHigh))
	require.ErrorIs(t, ds.SetPriority(t.Context(), "", PriorityHigh), ErrBadData)
}

func TestDownloadServiceUpdatePriorities(t *testing.T) {
	t.Parallel()

	ds := &DownloadService{C: testClient(t, "d.update_priorities", []string{testInfoHash}, 0)}
	require.NoError(t, ds.UpdatePriorities(t.Context(), testInfoHash))
}

func TestDownloadServiceLoadRaw(t *testing.T) {
	t.Parallel()

	data := []byte("d4:infodee")
	tests := []struct {
		name     string
		start    bool
		commands []string
		method   string
		wantArgs []any
	}{
		{name: "not started", method: "load.raw", wantArgs: []any{"", data}},
		{
			name: "started with commands", start: true, commands: []string{"d.custom1.set=tv"}, method: "load.raw_start",
			wantArgs: []any{"", data, "d.custom1.set=tv"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mockClient := NewMockClient(gomock.NewController(t))
			mockClient.EXPECT().Call(gomock.Any(), tt.method, tt.wantArgs...).Return(int64(0), nil)

			require.NoError(t, (&DownloadService{C: mockClient}).LoadRaw(t.Context(), data, tt.start, tt.commands...))
		})
	}
}

func TestDownloadServiceLoadRawRequiresData(t *testing.T) {
	t.Parallel()

	require.ErrorIs(t, (&DownloadService{C: &XMLRPCClient{}}).LoadRaw(t.Context(), nil, true), ErrBadData)
}
