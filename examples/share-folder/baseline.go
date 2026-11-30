package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/msfp-io/msfp-go"
	"github.com/msfp-io/msfp-go/wire"
)

// baseline makes the baseline of a copy (MSFP Media playing 2.7), as
// req.Served says (a transcode, or a remux when both streams are copied): the picture to H.264 High 4.1, 8-bit
// 4:2:0, tagged BT.709, unless it is copied; the audio track played to
// AAC-LC stereo at 48 kHz, unless it is copied; under a play's cap
// (req.MaxBitrateKbps), what it converts kept within it (capRates); as complete HLS with
// MPEG-TS segments, in a temporary folder the playback's Stop removes.
// ffmpeg makes the whole copy before the answer: simple, and fine for
// short files; a real host transcodes as the viewer plays.
func (f *folder) baseline(ctx context.Context, req msfp.StartRequest, path string) (msfp.Started, error) {
	if _, err := req.Admit(req.Served.Method); err != nil {
		return msfp.Started{}, err
	}
	dir, err := os.MkdirTemp("", "share-folder-baseline-")
	if err != nil {
		return msfp.Started{}, err // the engine releases what Admit counted
	}
	args := []string{"-nostdin", "-v", "error", "-i", path, "-map_metadata", "-1", "-sn", "-dn"}
	switch {
	case req.AudioOnly || req.Served.Video == "":
		args = append(args, "-vn")
	case req.Served.Video == wire.CodecCopy:
		args = append(args, "-map", "0:v:0", "-c:v", "copy")
	default:
		args = append(args, "-map", "0:v:0", "-c:v", "libx264", "-preset", "veryfast", "-profile:v", "high",
			"-level:v", "4.1", "-pix_fmt", "yuv420p", "-color_primaries", "bt709", "-color_trc", "bt709",
			"-colorspace", "bt709")
		if v, _ := capRates(req.MaxBitrateKbps, true); v > 0 {
			args = append(args, "-maxrate", strconv.Itoa(v)+"k", "-bufsize", strconv.Itoa(2*v)+"k")
		}
	}
	if track := strings.TrimPrefix(req.AudioTrack, "a"); track != "" {
		args = append(args, "-map", "0:"+track)
		if req.Served.Audio == wire.CodecCopy {
			args = append(args, "-c:a", "copy")
		} else {
			args = append(args, "-c:a", "aac", "-profile:a", "aac_low", "-ac", "2", "-ar", "48000")
			if _, a := capRates(req.MaxBitrateKbps, req.Served.Video != ""); a > 0 {
				args = append(args, "-b:a", strconv.Itoa(a)+"k")
			}
		}
	}
	args = append(args, "-f", "hls", "-hls_time", "6", "-hls_playlist_type", "vod",
		"-hls_segment_filename", filepath.Join(dir, "seg%d.ts"), "-master_pl_name", "master.m3u8",
		filepath.Join(dir, "v0.m3u8"))
	if out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		return msfp.Started{}, fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(string(out)))
	}
	f.mu.Lock()
	if f.made == nil {
		f.made = map[string]string{}
	}
	f.n++
	handle := fmt.Sprintf("made%d %s", f.n, req.Copy)
	f.made[handle] = dir
	f.mu.Unlock()
	return msfp.Started{Handle: handle, Method: wire.MethodTranscode, Protocol: wire.ProtocolHLS, PositionMs: req.StartMs}, nil
}

// capRates are the rates the baseline converts to under a play's cap
// (kbit/s, 0 for none): the video at most three quarters of it, the rest
// left to the audio, which is 128 kbit/s at most; a copy with no video
// gives the audio the whole cap, up to 128.
func capRates(capKbps int, video bool) (videoKbps, audioKbps int) {
	if capKbps <= 0 {
		return 0, 0
	}
	if !video {
		return 0, min(128, capKbps)
	}
	return max(1, capKbps*3/4), max(1, min(128, capKbps/4))
}
