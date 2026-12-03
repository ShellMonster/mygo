package mobile

import (
	"testing"
	"time"

	"github.com/egoist/mygo/internal/mobile/wire"
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/internal/wait"
)

func TestNowPlayingWire(t *testing.T) {
	b, h, app := startBackendApp(t)
	info := &platform.NowPlayingInfo{
		Title: "Track", Artist: "Artist", Artists: []string{"Artist", "Guest"}, Album: "Album",
		Artwork: []byte{1, 2, 3}, Duration: 2*time.Minute + 3*time.Second, Position: 4 * time.Second,
		Rate: 1.25, State: "paused", Commands: platform.MediaPlay | platform.MediaSeek,
	}
	onMain(b, func() { b.NowPlaying().Set(info) })
	wait.Until(t, "SetNowPlaying", func() bool { return h.called(wire.CallSetNowPlaying) })
	h.mu.Lock()
	msg := append([]byte(nil), h.msgs[len(h.msgs)-1]...)
	h.mu.Unlock()
	r := wire.Reader{Buf: msg}
	if op := r.Uvarint(); op != wire.CallSetNowPlaying {
		t.Fatalf("call = %d, want %d", op, wire.CallSetNowPlaying)
	}
	var got wire.SetNowPlaying
	got.Title, got.Artist, got.Artists, got.Album = r.String(), r.String(), r.Strings(), r.String()
	got.Artwork, got.DurationMs, got.PositionMs, got.Rate, got.State, got.Commands = r.Bytes(), r.Int(), r.Int(), r.Float(), r.String(), r.Int()
	if got.Title != info.Title || got.Artist != info.Artist || got.Album != info.Album || got.DurationMs != 123000 || got.PositionMs != 4000 || got.Rate != 1.25 || got.State != info.State || got.Commands != int(info.Commands) {
		t.Fatalf("SetNowPlaying = %+v", got)
	}
	if string(got.Artwork) != string(info.Artwork) || len(got.Artists) != 2 {
		t.Fatalf("media fields = %+v", got)
	}

	onMain(b, func() { b.NowPlaying().Set(nil) })
	wait.Until(t, "ClearNowPlaying", func() bool { return h.called(wire.CallClearNowPlaying) })

	h.onUI(func() {
		deliver(encodeEvent(func(w *wire.Writer) {
			w.Uvarint(wire.EventMediaCommand)
			w.Int(int(platform.MediaSeek))
			w.Int(1750)
		}), true)
	})
	mediaGot := wait.For(t, "MediaCommand", app.media)
	if mediaGot.cmd != platform.MediaSeek || mediaGot.pos != 1750*time.Millisecond {
		t.Fatalf("MediaCommand = %+v", mediaGot)
	}
}
