package mobile

import (
	"time"

	"github.com/egoist/mygo/internal/mobile/wire"
	"github.com/egoist/mygo/internal/platform"
)

// nowPlaying translates the platform NowPlaying contract into calls of the
// phone host. The host owns the native media session and reports commands back
// as EventMediaCommand.
type nowPlaying struct{ b *Backend }

func (b *Backend) NowPlaying() platform.NowPlaying { return nowPlaying{b: b} }

func (n nowPlaying) Set(info *platform.NowPlayingInfo) {
	if info == nil {
		n.b.call(&wire.ClearNowPlaying{}, nil)
		return
	}
	n.b.call(&wire.SetNowPlaying{
		Title:      info.Title,
		Artist:     info.Artist,
		Artists:    info.Artists,
		Album:      info.Album,
		Artwork:    info.Artwork,
		DurationMs: durationMilliseconds(info.Duration),
		PositionMs: durationMilliseconds(info.Position),
		Rate:       info.Rate,
		State:      info.State,
		Commands:   int(info.Commands),
	}, nil)
}

func durationMilliseconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int(d / time.Millisecond)
}
