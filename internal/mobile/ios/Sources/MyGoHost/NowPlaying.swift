import MediaPlayer
import UIKit

/// The iOS media session used by mygo.NowPlaying. It is created only when an
/// app calls SetNowPlaying, so apps that do not play media need no background
/// audio capability.
final class NowPlaying {
    private enum MediaCommandBit {
        static let play = 1
        static let pause = 2
        static let togglePlayPause = 4
        static let stop = 8
        static let next = 16
        static let previous = 32
        static let seek = 64
        static let raise = 128
    }

    static let shared = NowPlaying()

    private let center = MPNowPlayingInfoCenter.default()
    private let commands = MPRemoteCommandCenter.shared()
    private var targets: [(MPRemoteCommand, Any)] = []

    func set(_ c: SetNowPlayingCall) {
        removeTargets()

        let artist = c.artists.filter { !$0.isEmpty }.joined(separator: ", ")
        var info: [String: Any] = [
            MPMediaItemPropertyTitle: c.title,
            MPMediaItemPropertyArtist: artist.isEmpty ? c.artist : artist,
            MPMediaItemPropertyAlbumTitle: c.album,
            MPNowPlayingInfoPropertyElapsedPlaybackTime: Double(c.positionMs) / 1000,
            MPNowPlayingInfoPropertyPlaybackRate: c.state == "playing" ? c.rate : 0,
        ]
        if c.durationMs > 0 { info[MPMediaItemPropertyPlaybackDuration] = Double(c.durationMs) / 1000 }
        if !c.artwork.isEmpty, let image = UIImage(data: Data(c.artwork)) {
            info[MPMediaItemPropertyArtwork] = MPMediaItemArtwork(boundsSize: image.size) { _ in image }
        }
        center.nowPlayingInfo = info
        center.playbackState = c.state == "playing" ? .playing : c.state == "paused" ? .paused : .stopped

        let play = c.commands & MediaCommandBit.play != 0
        let pause = c.commands & MediaCommandBit.pause != 0
        let toggle = c.commands & MediaCommandBit.togglePlayPause != 0 || play && pause
        configure(commands.playCommand, enabled: play) { [weak self] _ in self?.send(command: MediaCommandBit.play); return .success }
        configure(commands.pauseCommand, enabled: pause) { [weak self] _ in self?.send(command: MediaCommandBit.pause); return .success }
        configure(commands.togglePlayPauseCommand, enabled: toggle) { [weak self] _ in self?.send(command: MediaCommandBit.togglePlayPause); return .success }
        configure(commands.stopCommand, enabled: c.commands & MediaCommandBit.stop != 0) { [weak self] _ in self?.send(command: MediaCommandBit.stop); return .success }
        configure(commands.nextTrackCommand, enabled: c.commands & MediaCommandBit.next != 0) { [weak self] _ in self?.send(command: MediaCommandBit.next); return .success }
        configure(commands.previousTrackCommand, enabled: c.commands & MediaCommandBit.previous != 0) { [weak self] _ in self?.send(command: MediaCommandBit.previous); return .success }
        configure(commands.changePlaybackPositionCommand, enabled: c.commands & MediaCommandBit.seek != 0) { [weak self] event in
            guard let event = event as? MPChangePlaybackPositionCommandEvent else { return .commandFailed }
            self?.send(command: MediaCommandBit.seek, positionMs: Int(event.positionTime * 1000))
            return .success
        }
    }

    func clear() {
        removeTargets()
        center.nowPlayingInfo = nil
        center.playbackState = .stopped
    }

    private func configure(_ command: MPRemoteCommand, enabled: Bool, handler: @escaping (MPRemoteCommandEvent?) -> MPRemoteCommandHandlerStatus) {
        command.isEnabled = enabled
        guard enabled else { return }
        targets.append((command, command.addTarget(handler: handler)))
    }

    private func removeTargets() {
        for (command, target) in targets { command.removeTarget(target) }
        targets.removeAll()
        commands.playCommand.isEnabled = false
        commands.pauseCommand.isEnabled = false
        commands.togglePlayPauseCommand.isEnabled = false
        commands.stopCommand.isEnabled = false
        commands.nextTrackCommand.isEnabled = false
        commands.previousTrackCommand.isEnabled = false
        commands.changePlaybackPositionCommand.isEnabled = false
    }

    private func send(command: Int, positionMs: Int = 0) {
        Go.send(Event.mediaCommand(command: command, positionMs: positionMs))
    }
}
