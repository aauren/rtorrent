# rtorrent

[![Go Reference](https://pkg.go.dev/badge/github.com/aauren/rtorrent/rtorrent.svg)](https://pkg.go.dev/github.com/aauren/rtorrent/rtorrent)
[![ci](https://github.com/aauren/rtorrent/actions/workflows/ci.yml/badge.svg)](https://github.com/aauren/rtorrent/actions/workflows/ci.yml)
[![golangci-lint](https://github.com/aauren/rtorrent/actions/workflows/lint.yml/badge.svg)](https://github.com/aauren/rtorrent/actions/workflows/lint.yml)

Package `rtorrent` implements a client for rTorrent's XML-RPC interface. MIT Licensed.

## Current State

This began as a fork of [mdlayher/rtorrent](https://github.com/mdlayher/rtorrent), which covers the
global transfer counters and the download list. Since then I've added per-download detail lookups,
the basic download commands (start, stop, close, erase, hash check, and moving the directory),
file, peer, and tracker services, and an SCGI transport so you can talk to rTorrent's socket
directly without putting a web server in front of it.

It's still pretty limited next to rTorrent's full command reference, and I tend to add commands as
I need them rather than aiming for coverage. The API isn't settled either, so you'll want to pin a
commit if you depend on it.

## Install

```bash
go get github.com/aauren/rtorrent
```

## Usage

Point the client at your rTorrent instance's XML-RPC endpoint, then hang the services off of it:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/aauren/rtorrent/rtorrent"
)

func main() {
	c, err := rtorrent.New("http://127.0.0.1:8080/RPC2", nil)
	if err != nil {
		log.Fatalf("connecting to rTorrent: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rate, err := c.DownloadRate(ctx)
	if err != nil {
		log.Fatalf("fetching download rate: %v", err)
	}
	fmt.Printf("downloading at %d B/s\n", rate)

	ds := &rtorrent.DownloadService{C: c}
	hashes, err := ds.Active(ctx)
	if err != nil {
		log.Fatalf("listing active downloads: %v", err)
	}

	ts := &rtorrent.TrackerService{C: c}
	for _, hash := range hashes {
		name, err := ds.BaseFilename(ctx, hash)
		if err != nil {
			log.Fatalf("fetching name for %s: %v", hash, err)
		}

		trackers, err := ts.TrackerWithDetails(ctx, rtorrent.NewTrackerNoIndex(hash),
			[]rtorrent.TrackerField{rtorrent.FieldURL, rtorrent.FieldSuccessCounter})
		if err != nil {
			log.Fatalf("fetching trackers for %s: %v", name, err)
		}

		for _, tracker := range trackers {
			fmt.Printf("%s: %s\n", name, tracker.GetFieldValueAsString(rtorrent.FieldURL))
		}
	}
}
```

`AllTrackerFields()` returns every field a tracker can be asked for, and the full API is documented
on [pkg.go.dev](https://pkg.go.dev/github.com/aauren/rtorrent/rtorrent).

`rtorrent.New()` gives each call a minute, including time spent waiting behind other calls and
reading the HTTP reply. If you need longer, use `rtorrent.NewWithTimeout(addr, transport, timeout)`.
Pass `0` to disable the timeout. `Close()` cancels pending requests and wakes queued callers.

Every call that talks to rTorrent also takes a `context.Context`, so you can cancel it or give it a
shorter deadline, and whichever of that and the client's timeout ends first wins. Keep in mind that
cancelling only stops us from waiting. If the request already made it to rTorrent, it may still run
it, so don't assume that a canceled `Erase()` or `Start()` didn't happen.

If rTorrent only has `network.scgi.open_port` or `network.scgi.open_local` set, you'll want to pass
an `SCGITransport` instead. The URL still has to parse, but only its path is sent along, as the
SCGI `REQUEST_URI`:

```go
// TCP, as set by network.scgi.open_port
c, err := rtorrent.New("http://scgi/RPC2", rtorrent.NewSCGITransport("tcp", "127.0.0.1:5000"))

// Or a unix socket, as set by network.scgi.open_local
c, err := rtorrent.New("http://scgi/RPC2", rtorrent.NewSCGITransport("unix", "/run/rtorrent/rpc.sock"))
```

SCGI has no authentication, and anyone who can reach it can run commands through rTorrent, so you'll
want to use a unix socket with tight permissions, or at the very least only listen on `127.0.0.1`.

`DownloadService.DownloadDetails()` fetches any set of `d.*` commands for one info-hash in a single
`system.multicall`, which is a lot cheaper than one call per field once you're polling.

If all you need is how many downloads there are, `DownloadService.ViewSize()` counts the ones in a
view without fetching their hashes, and `DownloadService.ViewSizes()` does it for several views in
one request, though it fails as a whole if any one of them does. Any view that rTorrent knows works,
including custom ones, and the one that `DownloadService.All()` lists is named `default`.

Not every rTorrent will run every command, so check for that with `errors.Is()`.
`rtorrent.ErrUnsupportedMethod` means that the command isn't available over XML-RPC (rTorrent may
still have it). `rtorrent.ErrMethodRefused` means that rTorrent refused to run it, usually because
v0.16.9 or later turns down commands like `view.size` on an untrusted connection (through
ruTorrent's `httprpc` plugin, for instance). These aren't only for view sizes, and what you fall
back to is up to you.

`DownloadService.DownloadDetails()` matches `rtorrent.ErrUnsupportedMethod` for an unavailable
command, but the `WithDetails` methods, like `DownloadService.DownloadWithDetails()`, don't. Any
other fault, like the one for an unknown view, can be read with `errors.As()` into an
`xmlrpc.FaultError` (from `github.com/kolo/xmlrpc`), which has the code and the message.

`SystemService` covers rTorrent as a whole (its version, `directory.default`, and the global
throttles), `DownloadService.LoadRaw()` adds a download from the bytes of a `.torrent` file, and
`DownloadService.SetPriority()` and `FileService.SetPriority()` set download and file priorities.
For anything the services don't wrap, `Client.Call()` sends any command as-is, something like the
following:

```go
// Global commands still take an empty target as their first argument
if _, err := c.Call(ctx, "throttle.max_uploads.global.set", "", 50); err != nil {
	log.Fatalf("setting the upload slots: %v", err)
}
```

## Development

The make targets run inside Docker by default, so pass `BUILD_IN_DOCKER=false` if you'd rather use
your local toolchain:

- **`make all`** - runs `lint`, `test`, and `build`, which is what CI checks
- **`make test`** - runs the tests with the race detector, shuffling, and coverage
- **`make lint`** - runs `golangci-lint`
- **`make genmoqs`** - regenerates the gomock mocks, pinned by the `tool` directive in `go.mod`
- **`make gofmt-fix`** - applies `goimports` and `gofmt -s`

PR's are always welcome! Thanks Matt for the original package that this is built on.
