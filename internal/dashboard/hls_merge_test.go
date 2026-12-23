package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func mediaTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
}

func mediaFixture(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ffmpeg", append([]string{"-nostdin", "-v", "error"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
}
func readPiece(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodeFrames(t *testing.T, dir, name string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-nostdin", "-i", name, "-map", "0:v:0", "-fps_mode", "passthrough", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	cmd.Dir = dir
	frames, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return frames
}

func prepareTrack(t *testing.T, dir string, index int, playlist string, parts map[string][]byte) hlsPlaylist {
	t.Helper()
	base, _ := url.Parse("https://cdn.example/video.m3u8")
	p, err := parseHLS(base, []byte("#EXTM3U\n"+playlist+"#EXT-X-ENDLIST\n"))
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: remoteTransport(func(req *http.Request) (*http.Response, error) {
		b, ok := parts[req.URL.Path[1:]]
		if !ok {
			t.Errorf("unexpected request %s", req.URL.Path)
		}
		return remoteResponse(req, string(b), int64(len(b))), nil
	})}
	progress := remoteProgress{event: remoteEvent{SegmentCount: len(p.segments)}}
	if err := downloadTrack(t.Context(), c, dir, index, p, &progress, 32<<20); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHLSMergeContinuity(t *testing.T) {
	mediaTools(t)
	origin := t.TempDir()
	for i, name := range []string{"a.ts", "b.ts"} {
		mediaFixture(t, origin, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d", 440*(i+1)), "-vf", []string{"null", "hflip"}[i], "-t", "1", "-c:v", "libx264", "-g", "12", "-c:a", "aac", "-f", "mpegts", name)
	}
	first, second := readPiece(t, origin, "a.ts"), readPiece(t, origin, "b.ts")
	a, b := decodeFrames(t, origin, "a.ts"), decodeFrames(t, origin, "b.ts")
	if len(a) != 24*160*90*3/2 || len(a) != len(b) || bytes.Equal(a, b) {
		t.Fatal("bad fixture")
	}
	// Change a continuity counter without removing a single byte of payload.
	gap := bytes.Clone(first)
	for pos := 188 * (len(gap) / 376); pos+188 <= len(gap); pos += 188 {
		if int(gap[pos+1]&31)*256+int(gap[pos+2]) == 256 {
			gap[pos+3] = (gap[pos+3] & 240) | ((gap[pos+3] + 1) & 15)
		}
	}
	if bytes.Equal(gap, first) {
		t.Fatal("missing test packet")
	}
	for _, tc := range []struct {
		name, playlist string
		parts          map[string][]byte
		want           []byte
	}{
		{"restart", "#EXTINF:1,\na.ts\n#EXT-X-DISCONTINUITY\n#EXTINF:1,\nb.ts\n", map[string][]byte{"a.ts": first, "b.ts": second}, append(bytes.Clone(a), b...)},
		{"counter", "#EXTINF:1,\na.ts\n", map[string][]byte{"a.ts": gap}, a},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := prepareTrack(t, dir, 0, tc.playlist, tc.parts)
			if err := remuxHLS(t.Context(), dir, []hlsPlaylist{p}, nil); err != nil {
				t.Fatal(err)
			}
			got := decodeFrames(t, dir, "video.mp4")
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("decoded %d frames, expected %d identical frames", len(got)/21600, len(tc.want)/21600)
			}
			t.Logf("verified %d frames in order", len(got)/21600)
			mediaFixture(t, dir, "-i", "video.mp4", "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
		})
	}
}

func TestHLSMergeRejectsShortVideo(t *testing.T) {
	mediaTools(t)
	dir := t.TempDir()
	mediaFixture(t, dir, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24", "-t", "1", "-c:v", "libx264", "-f", "mpegts", "sample.ts")
	p := prepareTrack(t, dir, 0, "#EXTINF:20,\nshort.ts\n", map[string][]byte{"short.ts": readPiece(t, dir, "sample.ts")})
	if err := remuxHLS(t.Context(), dir, []hlsPlaylist{p}, nil); err == nil || !strings.Contains(err.Error(), "ความยาว") {
		t.Fatal("accepted partial output or wrong error", err)
	}
}

func TestHLSVerifyTruncatedFaststart(t *testing.T) {
	mediaTools(t)
	dir := t.TempDir()
	mediaFixture(t, dir, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24", "-t", "2", "-c:v", "libx264", "-movflags", "+faststart", "video.mp4")
	b := readPiece(t, dir, "video.mp4")
	if err := os.Truncate(filepath.Join(dir, "video.mp4"), int64(len(b)*2/3)); err != nil {
		t.Fatal(err)
	}
	if err := verifyMP4(t.Context(), dir, []hlsPlaylist{{duration: 2}}, false); err == nil {
		t.Fatal("a valid MP4 header should not hide missing video packets")
	}
}

func TestHLSFailureDoesNotUpload(t *testing.T) {
	mediaTools(t)
	d := remoteServer(t, func(r *http.Request) (*http.Response, error) {
		var data string
		switch r.URL.Path {
		case "/scraper":
			data = `{"success":true,"data":{"m3u8Url":"https://cdn.example/master.m3u8"}}`
		case "/master.m3u8":
			data = "#EXTM3U\n#EXTINF:1,\na.ts?token=never-store\n#EXT-X-ENDLIST"
		case "/a.ts":
			data = "invalid piece"
		default:
			return nil, fmt.Errorf("unexpected request")
		}
		return remoteResponse(r, data, int64(len(data))), nil
	})
	d.scraperURL = "https://scrape.example/scraper"
	job := submitRemote(t, d, missavPayload)
	failed := waitJob(t, d, job.ID, "error")
	if !strings.Contains(failed.Error, "ชิ้นที่ 1") || failed.FileID != "" || len(d.service.List()) != 0 {
		t.Fatal(failed)
	}
	if files, _ := filepath.Glob(filepath.Join(d.staging, "missav-*")); len(files) > 0 {
		t.Fatal("leaked files", files)
	}
}

func TestHLSMergeCancellation(t *testing.T) {
	mediaTools(t)
	dir := t.TempDir()
	p := prepareTrack(t, dir, 0, "#EXTINF:1,\na.ts\n", map[string][]byte{"a.ts": []byte("not video")})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := remuxHLS(ctx, dir, []hlsPlaylist{p}, nil); err == nil {
		t.Fatal("cancelled job succeeded")
	}
}

func TestHLSMergeAudioFallback(t *testing.T) {
	mediaTools(t)
	dir := t.TempDir()
	// SMPTE 302M is valid in MPEG-TS but cannot be stream-copied to MP4.
	mediaFixture(t, dir, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "1", "-c:v", "libx264", "-c:a", "s302m", "-ar", "48000", "-ac", "2", "-strict", "-2", "-f", "mpegts", "sample.ts")
	track := prepareTrack(t, dir, 0, "#EXTINF:1,\na.ts\n", map[string][]byte{"a.ts": readPiece(t, dir, "sample.ts")})
	var states []string
	progress := remoteProgress{notify: func(e remoteEvent) error { states = append(states, e.Stage); return nil }}
	if err := remuxHLS(t.Context(), dir, []hlsPlaylist{track}, &progress); err != nil {
		t.Fatal(err)
	}
	streams, err := probeMedia(t.Context(), dir, "video.mp4", true, true)
	if err != nil || len(streams) != 2 || streams[0].Codec != "h264" || streams[1].Codec != "aac" || !progress.event.Reencoded || strings.Join(states, ",") != "merging,reencoding,verifying" {
		t.Fatal("expected H.264/AAC fallback", states, streams, err)
	}
}

func TestHLSMergeFMP4SeparateAudio(t *testing.T) {
	mediaTools(t)
	dir := t.TempDir()
	mediaFixture(t, dir, "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24", "-t", "2", "-c:v", "libx264", "-g", "24", "-f", "hls", "-hls_segment_type", "fmp4", "-hls_time", "1", "-hls_list_size", "0", "video.m3u8")
	mediaFixture(t, dir, "-f", "lavfi", "-i", "sine=frequency=440", "-t", "1", "-c:a", "aac", "-f", "adts", "a.aac")
	parts := map[string][]byte{}
	for _, file := range []string{"init.mp4", "video0.m4s", "video1.m4s", "a.aac"} {
		parts[file] = readPiece(t, dir, file)
	}
	video := prepareTrack(t, dir, 0, "#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:1,\nvideo0.m4s\n#EXTINF:1,\nvideo1.m4s\n", parts)
	audio := prepareTrack(t, dir, 1, "#EXTINF:1,\na.aac\n#EXTINF:1,\na.aac\n", parts)
	if err := remuxHLS(t.Context(), dir, []hlsPlaylist{video, audio}, nil); err != nil {
		t.Fatal(err)
	}
	mediaFixture(t, dir, "-i", "video.mp4", "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
}

func TestHLSMergeRejectsInvalidInputs(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/media")
	for _, bad := range []string{"NaN", "Inf", "0", "-10", "1\nfile secrets"} {
		if _, err := parseHLS(base, []byte("#EXTM3U\n#EXTINF:"+bad+",\nx.ts\n#EXT-X-ENDLIST")); err == nil {
			t.Fatal("accepted unsafe duration", bad)
		}
	}
	dir := t.TempDir()
	x := prepareTrack(t, dir, 0, "#EXTINF:1,\nsecret.ts?token=never-store\n", map[string][]byte{"secret.ts": []byte("ffconcat version 1.0\nfile 'secret'\n")})
	if err := remuxHLS(t.Context(), dir, []hlsPlaylist{x}, nil); err == nil || !strings.Contains(err.Error(), "ชิ้นที่ 1") || strings.Contains(err.Error(), "secret") {
		t.Fatal("expected safe piece-specific error", err)
	}
}

func TestHLSMergeDiagnostics(t *testing.T) {
	var exit exec.ExitError
	for _, msg := range []string{"No space left on device", "Permission denied", "Invalid data found when processing input"} {
		err := toolFailure("ffmpeg", &exit, "https://private.example/signed?token=never-store "+msg)
		if !strings.Contains(err.Error(), msg) || strings.Contains(err.Error(), "never-store") {
			t.Fatal(err)
		}
	}
}
