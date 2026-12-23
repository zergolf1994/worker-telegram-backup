package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Only worker-generated, relative file names enter an ffconcat script.
// Never give FFmpeg a network playlist or let it interpret a downloaded
// playlist as one of the segments.
func checkSegment(name string, audio bool) error {
	f, err := os.Open(name)
	if err != nil {
		return errHLSDisk
	}
	defer f.Close()
	var head [3 * 188]byte
	n, err := io.ReadFull(f, head[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return errHLSDisk
	}
	if audio && n >= 7 && head[0] == 0xff && head[1]&0xf6 == 0xf0 {
		return nil
	}
	if audio && n >= 10 && string(head[:3]) == "ID3" {
		return nil
	}
	if n < 188 || head[0] != 0x47 || n > 188 && head[188] != 0x47 || n > 376 && head[376] != 0x47 {
		return errSegment
	}
	return nil
}

func writeConcat(ctx context.Context, dir string, index int, p hlsPlaylist) error {
	var list strings.Builder
	list.WriteString("ffconcat version 1.0\n")
	for i, seg := range p.segments {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := pieceName(index, i)
		if err := checkSegment(filepath.Join(dir, name), index > 0); err != nil {
			return fmt.Errorf("แทร็ก %d ชิ้นที่ %d · %w", index+1, i+1, err)
		}
		// Use EXTINF to place each segment on the timeline, even when the
		// transport timestamps restart at a discontinuity.
		fmt.Fprintf(&list, "file '%s'\nduration %.6f\n", name, seg.seconds)
	}
	if err := os.WriteFile(filepath.Join(dir, listName(index)), []byte(list.String()), 0600); err != nil {
		return errHLSDisk
	}
	return nil
}

func mergeArgs(tracks []hlsPlaylist, encode bool) []string {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y"}
	for i, track := range tracks {
		args = append(args, "-protocol_whitelist", "file")
		if track.fmp4 {
			args = append(args, "-f", "mov", "-i", trackName(i))
		} else {
			args = append(args, "-fflags", "+genpts+igndts", "-format_whitelist", "concat,mpegts,aac", "-f", "concat", "-safe", "1", "-i", listName(i))
		}
	}
	args = append(args, "-map", "0:v:0")
	if len(tracks) > 1 {
		args = append(args, "-map", "1:a:0")
	} else {
		args = append(args, "-map", "0:a:0?")
	}
	if encode {
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p", "-threads:v", "2", "-c:a", "aac", "-b:a", "160k")
	} else {
		args = append(args, "-c", "copy")
	}
	return append(args, "-avoid_negative_ts", "make_zero", "-max_muxing_queue_size", "9999", "-map_metadata", "-1", "-movflags", "+faststart", "-f", "mp4", "video.mp4")
}

// Keep diagnostic text bounded. Select only known FFmpeg messages for the
// public dashboard and journal: raw stderr may contain media tags or URLs.
var mediaDiagnostics = []string{
	"No space left on device", "Disk quota exceeded", "Permission denied", "Read-only file system",
	"No such file or directory", "Cannot allocate memory", "Unrecognized option", "Option not found",
	"Unknown encoder", "Encoder not found", "Unknown decoder", "Decoder not found",
	"Could not find tag for codec", "codec not currently supported in container",
	"matches no streams", "does not contain any stream", "dimensions not set",
	"Error parsing ADTS frame header", "Malformed AAC bitstream", "Invalid NAL unit size",
	"corrupt input packet", "Non-monotonic DTS", "Non-monotonous DTS", "Timestamps are unset",
	"PES packet size mismatch", "Invalid data found when processing input", "moov atom not found",
	"Could not find codec parameters", "Could not write header", "Error muxing a packet",
	"Error while decoding stream", "Error opening input", "Error opening output",
}

var errMediaTool = errors.New("ตรวจสอบการติดตั้ง FFmpeg และ ffprobe ใน PATH ของ Worker")

func toolFailure(tool string, err error, stderr string) error {
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%s · Permission denied · %w", tool, errHLSDisk)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return fmt.Errorf("%s · %w", tool, errMediaTool)
	}
	lower := strings.ToLower(stderr)
	for _, msg := range mediaDiagnostics {
		if !strings.Contains(lower, strings.ToLower(msg)) {
			continue
		}
		switch msg {
		case "No space left on device", "Disk quota exceeded", "Permission denied", "Read-only file system":
			return fmt.Errorf("%s · %s · %w", tool, msg, errHLSDisk)
		case "Cannot allocate memory", "Unrecognized option", "Option not found":
			return fmt.Errorf("%s · %s · %w", tool, msg, errMediaTool)
		}
		return fmt.Errorf("%s · %s (exit %d)", tool, msg, exit.ExitCode())
	}
	return fmt.Errorf("%s · %v", tool, exit)
}

func mediaCommand(ctx context.Context, dir, tool string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Dir = dir
	// Output limits the error's stderr to a prefix and suffix. Only ffprobe
	// produces stdout, restricted to the stream fields requested below.
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, toolFailure(tool, err, string(exit.Stderr))
		}
		return nil, toolFailure(tool, err, "")
	}
	return data, nil
}

type mediaStream struct {
	Kind     string `json:"codec_type"`
	Codec    string `json:"codec_name"`
	Duration string `json:"duration"`
	Packets  string `json:"nb_read_packets"`
	Samples  string `json:"nb_frames"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

func probeMedia(ctx context.Context, dir, name string, mov, verify bool) ([]mediaStream, error) {
	args := []string{"-v", "error", "-protocol_whitelist", "file"}
	if mov {
		args = append(args, "-f", "mov")
	} else {
		args = append(args, "-format_whitelist", "mpegts,aac")
	}
	if verify {
		args = append(args, "-count_packets")
	}
	args = append(args, "-show_entries", "stream=codec_type,codec_name,duration,width,height,nb_frames,nb_read_packets", "-of", "json", name)
	data, err := mediaCommand(ctx, dir, "ffprobe", args)
	if err != nil {
		return nil, err
	}
	var report struct {
		Streams []mediaStream `json:"streams"`
	}
	if json.Unmarshal(data, &report) != nil || len(report.Streams) == 0 {
		return nil, errors.New("ffprobe ไม่พบข้อมูลภาพหรือเสียง")
	}
	return report.Streams, nil
}

func verifyMP4(ctx context.Context, dir string, tracks []hlsPlaylist, wantAudio bool) error {
	streams, err := probeMedia(ctx, dir, "video.mp4", true, true)
	if err != nil {
		return err
	}
	video, audio := false, false
	for _, s := range streams {
		expected := tracks[0].duration
		var label string
		switch s.Kind {
		case "video":
			video = s.Width > 0 && s.Height > 0
			label = "ภาพ"
		case "audio":
			audio = true
			if len(tracks) > 1 {
				expected = tracks[1].duration
			}
			label = "เสียง"
		default:
			continue
		}
		n, _ := strconv.ParseInt(s.Packets, 10, 64)
		// A faststart MP4 can have a complete sample table at the front
		// even when the last part of the media data is missing.
		declared, _ := strconv.ParseInt(s.Samples, 10, 64)
		if declared > 0 && n < declared {
			return fmt.Errorf("ffprobe อ่านแพ็กเก็ต%sไม่ครบ %d/%d", label, n, declared)
		}
		seconds, _ := strconv.ParseFloat(s.Duration, 64)
		if s.Codec == "" || n < 1 || seconds <= 0 || math.IsInf(seconds, 0) || math.IsNaN(seconds) {
			return fmt.Errorf("ffprobe ตรวจพบแทร็ก%sไม่สมบูรณ์", label)
		}
		// Allow minor rounding and encoder padding, but not a truncated track.
		if expected > 0 && math.Abs(expected-seconds) > min(2.0, max(0.35, expected*0.01)) {
			return fmt.Errorf("ความยาว%s %.2f วินาที ไม่ตรงกับเพลย์ลิสต์ %.2f วินาที", label, seconds, expected)
		}
	}
	if !video {
		return errors.New("ffprobe ไม่พบภาพใน MP4")
	}
	if wantAudio && !audio {
		return errors.New("ffprobe ไม่พบเสียงต้นฉบับใน MP4")
	}
	return nil
}

func setMergeStage(ctx context.Context, p *remoteProgress, stage string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if p == nil {
		return nil
	}
	p.event.Stage = stage
	if stage == "reencoding" {
		p.event.Reencoded = true
	}
	if p.report() != nil {
		return context.Canceled
	}
	return nil
}

func remuxHLS(ctx context.Context, dir string, tracks []hlsPlaylist, p *remoteProgress) error {
	if len(tracks) < 1 || len(tracks) > 2 {
		return errHLSPlaylist
	}
	if err := setMergeStage(ctx, p, "merging"); err != nil {
		return err
	}
	for i, track := range tracks {
		if len(track.segments) == 0 {
			return errHLSPlaylist
		}
		if !track.fmp4 {
			if err := writeConcat(ctx, dir, i, track); err != nil {
				return err
			}
		}
	}
	sample := pieceName(0, 0)
	if tracks[0].fmp4 {
		sample = trackName(0)
	}
	streams, err := probeMedia(ctx, dir, sample, tracks[0].fmp4, false)
	if err != nil {
		return err
	}
	wantAudio := len(tracks) > 1
	for _, s := range streams {
		if s.Kind == "audio" {
			wantAudio = true
		}
	}
	attempt := func(encode bool) error {
		if _, err := mediaCommand(ctx, dir, "ffmpeg", mergeArgs(tracks, encode)); err != nil {
			return err
		}
		if err := setMergeStage(ctx, p, "verifying"); err != nil {
			return err
		}
		return verifyMP4(ctx, dir, tracks, wantAudio)
	}
	err = attempt(false)
	if err == nil || errors.Is(err, errHLSDisk) || errors.Is(err, errMediaTool) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return err
	}
	log.Printf("MissAV MP4 stream copy failed (%v), retrying with H.264/AAC", err)
	if next := setMergeStage(ctx, p, "reencoding"); next != nil {
		return next
	}
	// The -y output belongs to this job's private temporary directory.
	if retry := attempt(true); retry != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("คัดลอกสตรีม · %v · เข้ารหัสใหม่ · %w", err, retry)
	}
	return nil
}
