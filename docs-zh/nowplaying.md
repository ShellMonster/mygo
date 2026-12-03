# 正在播放

`mygo.NowPlaying` 将当前曲目发布到系统媒体控件，并通过 `OnCommand` 接收播放、
暂停、停止、切换曲目和定位命令。

iOS 使用 `MPNowPlayingInfoCenter` 和 `MPRemoteCommandCenter`，Android 使用 API 21
提供的 `MediaSession`。封面支持 PNG 或 JPEG 字节。无效封面会被安全忽略，调用
`NowPlaying.Clear` 后会释放原生资源。

移动端媒体控件按需启用。只有调用 `NowPlaying.Set` 时才创建原生媒体会话；不调用它
的应用不会加载或配置媒体会话。MyGo 不会自动添加 iOS 的 `UIBackgroundModes`，也不会
自动添加 Android 的前台服务权限。

需要在后台继续播放音频的应用必须按平台规则自行选择加入配置。iOS 在
`ios.backgroundModes` 中加入 `"audio"`。Android 在应用或插件使用的配置和清单中声明
`android.permission.FOREGROUND_SERVICE_MEDIA_PLAYBACK` 权限及
`android:foregroundServiceType="mediaPlayback"` 服务类型。不在后台播放的应用应省略这些设置。

```go
mygo.NowPlaying.Set(mygo.NowPlayingInfo{
    Title: "Spring", Artist: "Vivaldi", Duration: 3 * time.Minute,
    Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaSeek,
})
defer mygo.NowPlaying.Clear()
```
