package rtorrent

import (
	"context"
	"fmt"
	"slices"
)

// Priority is a download's d.priority
type Priority int

const (
	PriorityOff Priority = iota
	PriorityLow
	PriorityNormal
	PriorityHigh
)

const (
	// downloadList is used in methods which retrieve a list of downloads.
	downloadList = "download_list"

	// downloadListMultiCall is used in methods which retrieve a list of downloads along with subsequent commands to call on each
	// See: https://rtorrent-docs.readthedocs.io/en/latest/cmd-ref.html#download-items-and-attributes for more info
	downloadListMultiCall = "d.multicall2"

	viewSize = "view.size"
)

// A DownloadService is a wrapper for Client methods which operate on downloads.
type DownloadService struct {
	C Client
}

// All retrieves a list of all downloads from rTorrent.
func (s *DownloadService) All(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList)
}

// Started retrieves a list of started downloads from rTorrent.
func (s *DownloadService) Started(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "started")
}

// Stopped retrieves a list of stopped downloads from rTorrent.
func (s *DownloadService) Stopped(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "stopped")
}

// Complete retrieves a list of complete downloads from rTorrent.
func (s *DownloadService) Complete(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "complete")
}

// Incomplete retrieves a list of incomplete downloads from rTorrent.
func (s *DownloadService) Incomplete(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "incomplete")
}

// Hashing retrieves a list of hashing downloads from rTorrent.
func (s *DownloadService) Hashing(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "hashing")
}

// Seeding retrieves a list of seeding downloads from rTorrent.
func (s *DownloadService) Seeding(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "seeding")
}

// Leeching retrieves a list of leeching downloads from rTorrent.
func (s *DownloadService) Leeching(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "leeching")
}

// Active retrieves a list of active downloads from rTorrent.
func (s *DownloadService) Active(ctx context.Context) ([]string, error) {
	return s.C.getStringSlice(ctx, downloadList, "active")
}

// ViewSize retrieves the number of downloads in a view, which is a lot cheaper than counting a list of their hashes.
// It takes any view that rTorrent knows, including custom ones, and the view that All lists is named "default".
func (s *DownloadService) ViewSize(ctx context.Context, view string) (int, error) {
	v, err := s.C.Call(ctx, viewSize, "", view)
	if err != nil {
		return 0, fmt.Errorf("%s of view %q: %w", viewSize, view, err)
	}

	size, err := viewCount(v)
	if err != nil {
		return 0, fmt.Errorf("%s of view %q: %w", viewSize, view, err)
	}
	return size, nil
}

func viewCount(v any) (int, error) {
	size, err := strictIntFromAny(v)
	if err != nil {
		return 0, err
	}
	if size < 0 {
		return 0, fmt.Errorf("%w: negative view size %d", ErrBadData, size)
	}
	return size, nil
}

// ViewSizes retrieves the number of downloads in each view with a single request, returning one size per view in the
// order given. If any one of them fails the whole call does, so it never returns only some of the sizes.
// ErrUnsupportedMethod can mean that either system.multicall or view.size isn't available, so try ViewSize before
// giving up on sizes.
func (s *DownloadService) ViewSizes(ctx context.Context, views ...string) ([]int, error) {
	if len(views) == 0 {
		return []int{}, nil
	}

	// We don't use multicallEntryFor here because it would split a view's name on commas
	calls := make([]multicallEntry, 0, len(views))
	for _, view := range views {
		calls = append(calls, multicallEntry{MethodName: viewSize, Params: []any{"", view}})
	}

	results, err := multicall(ctx, s.C, calls)
	if err != nil {
		return nil, err
	}

	sizes := make([]int, 0, len(views))
	for i, result := range results {
		v, err := multicallValue(result)
		if err != nil {
			return nil, fmt.Errorf("%s of view %q: %w", viewSize, views[i], err)
		}
		size, err := viewCount(v)
		if err != nil {
			return nil, fmt.Errorf("%s of view %q: %w", viewSize, views[i], err)
		}
		sizes = append(sizes, size)
	}
	return sizes, nil
}

// DownloadWithDetails retrieves a list of downloads from rTorrent along with additional details as specified by the commands slice.
func (s *DownloadService) DownloadWithDetails(ctx context.Context, commands []string) ([][]any, error) {
	return s.C.getSliceSlice(ctx, downloadListMultiCall, slices.Concat([]string{"default"}, commands)...)
}

// DownloadDetails retrieves the given commands for one download in a single round trip, returning one value per
// command in order. Commands take the same d.multicall2 form DownloadWithDetails expects, so "d.name=" and
// "d.custom=label" both work, as does a bare "d.name".
func (s *DownloadService) DownloadDetails(ctx context.Context, infoHash string, commands []string) ([]any, error) {
	return s.C.multicallByHash(ctx, infoHash, commands...)
}

// Start starts a download, by its info-hash.
func (s *DownloadService) Start(ctx context.Context, infoHash string) error {
	return s.C.commandByHash(ctx, "d.start", infoHash)
}

// Stop stops a download without closing its files, by its info-hash.
func (s *DownloadService) Stop(ctx context.Context, infoHash string) error {
	return s.C.commandByHash(ctx, "d.stop", infoHash)
}

// Open opens a download's files, by its info-hash.
func (s *DownloadService) Open(ctx context.Context, infoHash string) error {
	return s.C.commandByHash(ctx, "d.open", infoHash)
}

// Close closes a download's files, by its info-hash. rTorrent refuses to move a download's directory while it's open.
func (s *DownloadService) Close(ctx context.Context, infoHash string) error {
	return s.C.commandByHash(ctx, "d.close", infoHash)
}

// Erase removes a download from rTorrent, by its info-hash. rTorrent itself leaves the data on disk, but a lot of
// setups (ruTorrent's default config, for one) hook event.download.erased to delete it, so don't count on that.
func (s *DownloadService) Erase(ctx context.Context, infoHash string) error {
	return s.C.commandByHash(ctx, "d.erase", infoHash)
}

// CheckHash queues a hash check of a download's data, by its info-hash. It returns before the check finishes.
func (s *DownloadService) CheckHash(ctx context.Context, infoHash string) error {
	return s.C.commandByHash(ctx, "d.check_hash", infoHash)
}

// SetDirectory points a download at a new directory, by its info-hash. For a multi-file download rTorrent appends the
// download's name, so dir is the parent of the download's own folder.
func (s *DownloadService) SetDirectory(ctx context.Context, infoHash, dir string) error {
	return s.C.commandByHash(ctx, "d.directory.set", infoHash, dir)
}

// SetMessage replaces a download's message, by its info-hash. An empty msg clears it.
func (s *DownloadService) SetMessage(ctx context.Context, infoHash, msg string) error {
	return s.C.commandByHash(ctx, "d.message.set", infoHash, msg)
}

// SetCustom1 sets a download's custom1 field, by its info-hash, which ruTorrent and most tools use as the label.
func (s *DownloadService) SetCustom1(ctx context.Context, infoHash, value string) error {
	return s.C.commandByHash(ctx, "d.custom1.set", infoHash, value)
}

// SetPriority sets a download's priority, by its info-hash. PriorityOff keeps it from transferring at all.
func (s *DownloadService) SetPriority(ctx context.Context, infoHash string, priority Priority) error {
	if infoHash == "" {
		return fmt.Errorf("%w: d.priority.set requires an info-hash", ErrBadData)
	}
	_, err := s.C.Call(ctx, "d.priority.set", infoHash, int(priority))
	return err
}

// UpdatePriorities applies file priorities set with FileService.SetPriority, by the download's info-hash.
func (s *DownloadService) UpdatePriorities(ctx context.Context, infoHash string) error {
	return s.C.commandByHash(ctx, "d.update_priorities", infoHash)
}

// LoadRaw adds a download from the contents of a .torrent file, starting it when start is set. Each command runs
// against the new download first, in the d.multicall2 form ("d.custom1.set=tv"), which splits on commas. rTorrent
// caps an XML-RPC request at network.xmlrpc.size_limit, and base64 makes the file a third bigger on the wire.
func (s *DownloadService) LoadRaw(ctx context.Context, data []byte, start bool, commands ...string) error {
	if len(data) == 0 {
		return fmt.Errorf("%w: load.raw requires the contents of a .torrent file", ErrBadData)
	}
	method := "load.raw"
	if start {
		method = "load.raw_start"
	}
	_, err := s.C.Call(ctx, method, argsToAny([]any{"", data}, commands)...)
	return err
}

// BaseFilename retrieves the base filename shown in the rTorrent UI for a specific download, by its info-hash.
func (s *DownloadService) BaseFilename(ctx context.Context, infoHash string) (string, error) {
	return s.C.getString(ctx, "d.base_filename", infoHash)
}

// DownloadRate retrieves the current download rate in bytes for a specific download, by its info-hash.
func (s *DownloadService) DownloadRate(ctx context.Context, infoHash string) (int, error) {
	return s.C.getInt(ctx, "d.down.rate", infoHash)
}

// DownloadTotal retrieves the total bytes downloaded for a specific download, by its info-hash.
func (s *DownloadService) DownloadTotal(ctx context.Context, infoHash string) (int, error) {
	return s.C.getInt(ctx, "d.down.total", infoHash)
}

// UploadRate retrieves the current upload rate in bytes for a specific download, by its info-hash.
func (s *DownloadService) UploadRate(ctx context.Context, infoHash string) (int, error) {
	return s.C.getInt(ctx, "d.up.rate", infoHash)
}

// UploadTotal retrieves the total bytes uploaded for a specific download, by its info-hash.
func (s *DownloadService) UploadTotal(ctx context.Context, infoHash string) (int, error) {
	return s.C.getInt(ctx, "d.up.total", infoHash)
}
