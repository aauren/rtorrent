package rtorrent

import (
	"fmt"
	"io"
	"net/http"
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
		call   func(*DownloadService) ([]string, error)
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

			got, err := tt.call(ds)
			require.NoError(t, err)
			assert.Equal(t, testDownloads, got)
		})
	}
}

func TestDownloadServiceViewSize(t *testing.T) {
	t.Parallel()

	const customView = "my_view"

	ds := &DownloadService{C: testClient(t, "view.size", []string{"", customView}, 22)}

	got, err := ds.ViewSize(customView)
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

			got, err := ds.ViewSize("default")
			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDownloadServiceViewSizePassesOnFaults(t *testing.T) {
	t.Parallel()

	ds := &DownloadService{C: testReplyClient(t, func(w http.ResponseWriter, _ string) {
		_, _ = io.WriteString(w, `<?xml version="1.0"?><methodResponse><fault><value><struct>
<member><name>faultCode</name><value><i8>-506</i8></value></member>
<member><name>faultString</name><value><string>method 'view.size' not defined</string></value></member>
</struct></value></fault></methodResponse>`)
	})}

	_, err := ds.ViewSize("default")
	require.ErrorIs(t, err, ErrUnsupportedMethod)
	require.NotErrorIs(t, err, ErrBadData)
	var fault xmlrpc.FaultError
	require.ErrorAs(t, err, &fault)
	assert.Equal(t, -506, fault.Code)
	assert.ErrorContains(t, err, `view.size of view "default": `)
}

func TestDownloadServiceCountersByInfoHash(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		call   func(*DownloadService, string) (int, error)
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

			got, err := tt.call(ds, testInfoHash)
			require.NoError(t, err)
			assert.Equal(t, testBytes, got)
		})
	}
}

func TestDownloadServiceBaseFilename(t *testing.T) {
	t.Parallel()

	const wantName = "foobar"

	ds := &DownloadService{C: testClient(t, "d.base_filename", []string{testInfoHash}, wantName)}

	got, err := ds.BaseFilename(testInfoHash)
	require.NoError(t, err)
	assert.Equal(t, wantName, got)
}

func TestDownloadServiceCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		method     string
		wantParams []string
		call       func(*DownloadService) error
	}{
		{"start", "d.start", []string{testInfoHash}, func(s *DownloadService) error { return s.Start(testInfoHash) }},
		{"stop", "d.stop", []string{testInfoHash}, func(s *DownloadService) error { return s.Stop(testInfoHash) }},
		{"open", "d.open", []string{testInfoHash}, func(s *DownloadService) error { return s.Open(testInfoHash) }},
		{"close", "d.close", []string{testInfoHash}, func(s *DownloadService) error { return s.Close(testInfoHash) }},
		{"erase", "d.erase", []string{testInfoHash}, func(s *DownloadService) error { return s.Erase(testInfoHash) }},
		{"check hash", "d.check_hash", []string{testInfoHash}, func(s *DownloadService) error { return s.CheckHash(testInfoHash) }},
		{
			"set directory", "d.directory.set", []string{testInfoHash, "/data/label"},
			func(s *DownloadService) error { return s.SetDirectory(testInfoHash, "/data/label") },
		},
		{
			"set message", "d.message.set", []string{testInfoHash, "hi"},
			func(s *DownloadService) error { return s.SetMessage(testInfoHash, "hi") },
		},
		{
			"set custom1", "d.custom1.set", []string{testInfoHash, "tv"},
			func(s *DownloadService) error { return s.SetCustom1(testInfoHash, "tv") },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ds := &DownloadService{C: testClient(t, tt.method, tt.wantParams, 0)}
			require.NoError(t, tt.call(ds))
		})
	}
}

func TestDownloadServiceCommandsRequireInfoHash(t *testing.T) {
	t.Parallel()

	ds := &DownloadService{C: &XMLRPCClient{}}
	require.ErrorIs(t, ds.Erase(""), ErrBadData)
	require.ErrorIs(t, ds.SetDirectory("", "/tmp"), ErrBadData)
}

func TestDownloadServiceDetails(t *testing.T) {
	t.Parallel()

	mockClient := NewMockClient(gomock.NewController(t))
	ds := &DownloadService{C: mockClient}

	mockClient.EXPECT().multicallByHash(testInfoHash, testMethod, "d.complete=").Return([]any{testName, int64(1)}, nil)

	got, err := ds.DownloadDetails(testInfoHash, []string{testMethod, "d.complete="})
	require.NoError(t, err)
	assert.Equal(t, []any{testName, int64(1)}, got)
}

func TestDownloadServiceWithDetails(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockClient := NewMockClient(ctrl)
	ds := &DownloadService{C: mockClient}

	// DownloadWithDetails always prepends "default" to the caller's commands
	mockClient.EXPECT().getSliceSlice(downloadListMultiCall, "default", "d.name=").
		Return([][]any{{testName}}, nil)

	got, err := ds.DownloadWithDetails([]string{"d.name="})
	require.NoError(t, err)
	assert.Equal(t, [][]any{{testName}}, got)
}

func TestDownloadServiceSetPriority(t *testing.T) {
	t.Parallel()

	mockClient := NewMockClient(gomock.NewController(t))
	ds := &DownloadService{C: mockClient}

	mockClient.EXPECT().Call("d.priority.set", testInfoHash, int(PriorityHigh)).Return(int64(0), nil)

	require.NoError(t, ds.SetPriority(testInfoHash, PriorityHigh))
	require.ErrorIs(t, ds.SetPriority("", PriorityHigh), ErrBadData)
}

func TestDownloadServiceUpdatePriorities(t *testing.T) {
	t.Parallel()

	ds := &DownloadService{C: testClient(t, "d.update_priorities", []string{testInfoHash}, 0)}
	require.NoError(t, ds.UpdatePriorities(testInfoHash))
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
			mockClient.EXPECT().Call(tt.method, tt.wantArgs...).Return(int64(0), nil)

			require.NoError(t, (&DownloadService{C: mockClient}).LoadRaw(data, tt.start, tt.commands...))
		})
	}
}

func TestDownloadServiceLoadRawRequiresData(t *testing.T) {
	t.Parallel()

	require.ErrorIs(t, (&DownloadService{C: &XMLRPCClient{}}).LoadRaw(nil, true), ErrBadData)
}
