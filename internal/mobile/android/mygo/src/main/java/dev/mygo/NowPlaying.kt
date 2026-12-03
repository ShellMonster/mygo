package dev.mygo

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.MediaMetadata
import android.media.session.MediaSession
import android.media.session.PlaybackState

/** Android's system media session for mygo.NowPlaying. */
object NowPlaying {
    private const val MEDIA_PLAY = 1L
    private const val MEDIA_PAUSE = 2L
    private const val MEDIA_TOGGLE_PLAY_PAUSE = 4L
    private const val MEDIA_STOP = 8L
    private const val MEDIA_NEXT = 16L
    private const val MEDIA_PREVIOUS = 32L
    private const val MEDIA_SEEK = 64L
    private const val MEDIA_RAISE = 128L

    private var session: MediaSession? = null
    private var artwork: Bitmap? = null
    private var last: SetNowPlayingCall? = null

    fun set(c: SetNowPlayingCall) {
        last = c
        apply(c)
    }

    fun clear() {
        last = null
        release()
    }

    /** Releases native resources while retaining the latest info for a new Activity. */
    fun release() {
        session?.isActive = false
        session?.release()
        session = null
        artwork = null
    }

    fun attach() {
        last?.let(::apply)
    }

    private fun apply(c: SetNowPlayingCall) {
        val s = session ?: MediaSession(HostImpl.app, "MyGo NowPlaying").also {
            it.setCallback(callback)
            it.setFlags(MediaSession.FLAG_HANDLES_MEDIA_BUTTONS or MediaSession.FLAG_HANDLES_TRANSPORT_CONTROLS)
            session = it
        }

        artwork = decodeArtwork(c.artwork)
        val artist = c.artists.filter { it.isNotEmpty() }.joinToString(", ").ifEmpty { c.artist }
        val metadata = MediaMetadata.Builder()
            .putString(MediaMetadata.METADATA_KEY_TITLE, c.title)
            .putString(MediaMetadata.METADATA_KEY_ARTIST, artist)
            .putString(MediaMetadata.METADATA_KEY_ALBUM, c.album)
            .putLong(MediaMetadata.METADATA_KEY_DURATION, c.durationMs.coerceAtLeast(0))
        artwork?.let { metadata.putBitmap(MediaMetadata.METADATA_KEY_ALBUM_ART, it) }
        s.setMetadata(metadata.build())

        val actions = actions(c.commands)
        val state = when (c.state) {
            "paused" -> PlaybackState.STATE_PAUSED
            "stopped" -> PlaybackState.STATE_STOPPED
            else -> PlaybackState.STATE_PLAYING
        }
        val speed: Float = if (state == PlaybackState.STATE_PLAYING) {
            if (c.rate == 0.0) 1f else c.rate.toFloat()
        } else {
            0f
        }
        s.setPlaybackState(PlaybackState.Builder().setActions(actions)
            .setState(state, c.positionMs.coerceAtLeast(0), speed)
            .build())
        s.isActive = true
    }

    private fun decodeArtwork(bytes: ByteArray): Bitmap? {
        if (bytes.isEmpty()) return null
        return try {
            BitmapFactory.decodeByteArray(bytes, 0, bytes.size)?.takeUnless { it.isRecycled }
        } catch (_: RuntimeException) {
            null
        }
    }

    private fun actions(commands: Long): Long {
        var actions = 0L
        if (commands and MEDIA_PLAY != 0L) actions = actions or PlaybackState.ACTION_PLAY
        if (commands and MEDIA_PAUSE != 0L) actions = actions or PlaybackState.ACTION_PAUSE
        val hasToggle = (commands and MEDIA_TOGGLE_PLAY_PAUSE != 0L) ||
            (commands and MEDIA_PLAY != 0L && commands and MEDIA_PAUSE != 0L)
        if (hasToggle) actions = actions or PlaybackState.ACTION_PLAY_PAUSE
        if (commands and MEDIA_STOP != 0L) actions = actions or PlaybackState.ACTION_STOP
        if (commands and MEDIA_NEXT != 0L) actions = actions or PlaybackState.ACTION_SKIP_TO_NEXT
        if (commands and MEDIA_PREVIOUS != 0L) actions = actions or PlaybackState.ACTION_SKIP_TO_PREVIOUS
        if (commands and MEDIA_SEEK != 0L) actions = actions or PlaybackState.ACTION_SEEK_TO
        return actions
    }

    private val callback = object : MediaSession.Callback() {
        override fun onPlay() = sendPlayPause(MEDIA_PLAY)
        override fun onPause() = sendPlayPause(MEDIA_PAUSE)
        override fun onStop() = send(MEDIA_STOP)
        override fun onSkipToNext() = send(MEDIA_NEXT)
        override fun onSkipToPrevious() = send(MEDIA_PREVIOUS)
        override fun onSeekTo(position: Long) = send(MEDIA_SEEK, position)
    }

    private fun sendPlayPause(command: Long) {
        val commands = last?.commands ?: return
        when {
            commands and command != 0L -> send(command)
            commands and MEDIA_TOGGLE_PLAY_PAUSE != 0L -> send(MEDIA_TOGGLE_PLAY_PAUSE)
        }
    }

    private fun send(command: Long, positionMs: Long = 0) {
        Go.send(Event.mediaCommand(command, positionMs))
    }
}
