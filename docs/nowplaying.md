# Now Playing

`mygo.NowPlaying` publishes the current track to the system media controls and
delivers play, pause, stop, track, and seek commands to `OnCommand`.

On iOS, the mobile backend uses `MPNowPlayingInfoCenter` and
`MPRemoteCommandCenter`. On Android, it uses the API 21 `MediaSession` APIs.
Artwork may be PNG or JPEG bytes. The backend decodes invalid artwork safely
and clears native resources when `NowPlaying.Clear` is called.

Mobile media controls are opt-in. Calling `NowPlaying.Set` creates the native
media session, while apps that never call it do not load or configure a media
session. MyGo does not add iOS `UIBackgroundModes` or Android foreground-service
permissions automatically.

Apps that continue audio while backgrounded must opt in to the platform rules
in their app configuration. For iOS, add `"audio"` to `ios.backgroundModes`.
For Android, declare `android.permission.FOREGROUND_SERVICE_MEDIA_PLAYBACK` and
`android:foregroundServiceType="mediaPlayback"` in the app configuration and
manifest used by that app or plugin.
Apps that stop audio when backgrounded should leave these settings out.

```go
mygo.NowPlaying.Set(mygo.NowPlayingInfo{
    Title: "Spring", Artist: "Vivaldi", Duration: 3 * time.Minute,
    Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaSeek,
})
defer mygo.NowPlaying.Clear()
```
