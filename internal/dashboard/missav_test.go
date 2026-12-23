package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const missavPayload = `{"url":"https://www.missav.ws/en/sample-123?token=never-store#time","partSizeMB":1,"channel":"processed"}`

func TestMissAVOnlyRecognizedHosts(t *testing.T) {
	for host, want := range map[string]bool{"missav.ai": true, "www.MISSAV.ws": true, "missav.ws": true, "missav.ai.invalid": false, "evilmissav.ai": false, "x.missav.ai": false} {
		u, _ := url.Parse("https://" + host + "/test")
		if isMissAV(u) != want {
			t.Error(host)
		}
	}
	d := remoteServer(t, func(*http.Request) (*http.Response, error) { t.Fatal("unexpected request"); return nil, nil })
	if w := remotePost(d, missavPayload, false); w.Code != 400 || !strings.Contains(w.Body.String(), "URL Scraping") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestMissAVBackgroundRestore(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("needs ffmpeg")
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), ff, "-hide_banner", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=s=160x90:r=12", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "2", "-c:v", "libx264", "-g", "6", "-c:a", "aac", "-f", "hls", "-hls_time", "0.5", "-hls_list_size", "0", "video.m3u8")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	release := make(chan struct{})
	d := remoteServer(t, func(r *http.Request) (*http.Response, error) {
		var data string
		switch r.URL.Host + r.URL.Path {
		case "scrape.example/scraper":
			var post map[string]string
			if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&post) != nil || post["url"] != "https://missav.ai/en/sample-123" {
				t.Error("bad scraper request", post)
			}
			data = `{"success":true,"data":{"code":"sample-123","title":"Example","accessible":true,"m3u8Url":"https://cdn.surrit.com/master.m3u8?token=never-store"}}`
		case "cdn.surrit.com/master.m3u8":
			if r.Header.Get("Referer") != "https://missav.ai/" || r.URL.RawQuery != "token=never-store" {
				t.Error("missing headers or signature")
			}
			data = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=99999,RESOLUTION=80x45\nlow.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=5000,RESOLUTION=160x90\nhigh/video.m3u8\n"
		default:
			if !strings.HasPrefix(r.URL.Path, "/high/video") || r.URL.Host != "cdn.surrit.com" {
				return nil, fmt.Errorf("unexpected resource")
			}
			if strings.HasSuffix(r.URL.Path, ".ts") {
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			b, err := os.ReadFile(filepath.Join(dir, filepath.Base(r.URL.Path)))
			if err != nil {
				return nil, err
			}
			data = string(b)
		}
		return remoteResponse(r, data, int64(len(data))), nil
	})
	d.scraperURL = "https://scrape.example/scraper"
	job := submitRemote(t, d, missavPayload)
	waitJob(t, d, job.ID, "hls")
	close(release)
	j := waitJob(t, d, job.ID, "done")
	if j.Name != "SAMPLE-123.mp4" || j.Channel != "processed" || j.Done != j.Total || j.Total == 0 {
		t.Fatal(j)
	}
	var buf bytes.Buffer
	if err := d.service.Restore(t.Context(), j.FileID, 0, &buf); err != nil || buf.Len() < 12 || string(buf.Bytes()[4:8]) != "ftyp" {
		t.Fatal("restore", err)
	}
	verify := exec.CommandContext(t.Context(), ff, "-v", "error", "-xerror", "-i", "pipe:0", "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
	verify.Stdin = &buf
	if b, err := verify.CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	if files, _ := filepath.Glob(filepath.Join(d.staging, "missav-*")); len(files) > 0 {
		t.Fatal("leaked files", files)
	}
}

func TestMissAVRejectsUnsafeMedia(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	for _, data := range []string{
		`{"success":false,"error":"never-store"}`,
		`{"success":true,"data":{"accessible":false,"m3u8Url":"https://media.example/x"}}`,
		`{"success":true,"data":{"m3u8Url":"http://127.0.0.1/x?never-store"}}`,
		`{"success":true,"data":{"m3u8Url":"https://cdn.example/x"}}`,
	} {
		d := remoteServer(t, func(r *http.Request) (*http.Response, error) {
			body := data
			switch r.URL.Host {
			case "scrape.example":
			case "cdn.example":
				body = "#EXTM3U\n#EXTINF:5,\nhttp://169.254.169.254/data?never-store\n#EXT-X-ENDLIST"
			default:
				t.Errorf("unexpected fetch %s", r.URL.Host)
				return nil, context.Canceled
			}
			return remoteResponse(r, body, int64(len(body))), nil
		})
		d.scraperURL = "https://scrape.example/scraper"
		if w := remotePost(d, missavPayload, false); w.Code < 400 || strings.Contains(w.Body.String(), "never-store") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestHLSPlaylistAndRanges(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/a/playlist.m3u8?never-store")
	p, err := parseHLS(base, []byte("#EXTM3U\n#EXT-X-MAP:URI=\"file.mp4\",BYTERANGE=\"4@0\"\n#EXTINF:2,\n#EXT-X-BYTERANGE:4@4\nfile.mp4\n#EXTINF:2,\n#EXT-X-BYTERANGE:3\nfile.mp4\n#EXT-X-ENDLIST"))
	if err != nil || len(p.segments) != 3 || p.segments[2].offset != 8 || p.segments[2].length != 3 || !p.fmp4 {
		t.Fatal(p, err)
	}
	for _, bad := range []string{"#EXT-X-KEY:METHOD=AES-128\n#EXTINF:2,\na.ts", "#EXTINF:2,\nfile:///test", "#EXTINF:2,\n#EXT-X-BYTERANGE:4\na.ts", "#EXTINF:2,\n#EXT-X-BYTERANGE:1@9223372036854775807\na.ts", "#EXTINF:2,\na.ts\n#EXT-X-GAP\n#EXTINF:2,\nb.ts"} {
		if _, err := parseHLS(base, []byte("#EXTM3U\n"+bad+"\n#EXT-X-ENDLIST")); err == nil {
			t.Error("accepted", bad)
		}
	}
	d := remoteServer(t, func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Range") != "bytes=8-10" {
			t.Error("incorrect range")
		}
		resp := remoteResponse(r, "abc", 3)
		resp.StatusCode = 206
		resp.Header.Set("Content-Range", "bytes 7-9/11")
		return resp, nil
	})
	if err := downloadSegment(t.Context(), d.remote, p.segments[2], io.Discard, 100); err == nil {
		t.Fatal("wrong range accepted")
	}
}

func TestMissAVCancelAndCleanup(t *testing.T) {
	if !ffmpegAvailable() {
		t.Skip("needs ffmpeg")
	}
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/scraper":
			body = `{"success":true,"data":{"title":"Example","m3u8Url":"https://cdn.example/playlist"}}`
		case "/playlist":
			body = "#EXTM3U\n#EXTINF:5,\nsegment.ts\n#EXT-X-ENDLIST\n"
		case "/segment.ts":
			<-req.Context().Done()
			return nil, req.Context().Err()
		default:
			t.Error("unexpected request")
		}
		return remoteResponse(req, body, int64(len(body))), nil
	})
	d.scraperURL = "https://scrape.example/scraper"
	job := submitRemote(t, d, missavPayload)
	j := waitJob(t, d, job.ID, "hls")
	if j.Name != "Example.mp4" || !strings.Contains(request(d, "GET", jobsURL, nil).Body.String(), `"segmentCount":1`) {
		t.Fatal(j)
	}
	if w := request(d, "DELETE", jobsURL+"/"+job.ID, nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	waitJob(t, d, job.ID, "cancelled")
	if files, _ := filepath.Glob(filepath.Join(d.staging, "missav-*")); len(files) > 0 || len(d.service.List()) != 0 {
		t.Fatal("cancelled transfer left files", files)
	}
}

func TestHLSTracksAndOrder(t *testing.T) {
	base, _ := url.Parse("https://cdn.example/master")
	signal := make(chan struct{})
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/master":
			body = "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",URI=\"alt.m3u8\"\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",DEFAULT=YES,URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=1000,CODECS=\"avc1,mp4a\",AUDIO=\"aud\"\nvideo.m3u8"
		case "/video.m3u8":
			body = "#EXTM3U\n#EXTINF:3,\n1.ts\n#EXTINF:3,\n2.ts\n#EXT-X-ENDLIST"
		case "/audio.m3u8":
			body = "#EXTM3U\n#EXTINF:6,\naudio.aac\n#EXT-X-ENDLIST"
		case "/1.ts":
			select {
			case <-signal:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
			body = "first"
		case "/2.ts":
			close(signal)
			body = "second"
		default:
			t.Error("unexpected request")
		}
		return remoteResponse(req, body, int64(len(body))), nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tracks, err := loadHLSTracks(ctx, d.remote, base)
	if err != nil || len(tracks) != 2 || tracks[1].segments[0].url.Path != "/audio.aac" {
		t.Fatal(err, tracks)
	}
	dir := t.TempDir()
	p := remoteProgress{event: remoteEvent{SegmentCount: 2}}
	if err := downloadTrack(ctx, d.remote, dir, 0, tracks[0], &p, 30); err != nil {
		t.Fatal(err)
	}
	a := readPiece(t, dir, pieceName(0, 0))
	b := readPiece(t, dir, pieceName(0, 1))
	if string(a) != "first" || string(b) != "second" || p.event.Segments != 2 || p.event.Done != 11 {
		t.Fatal(string(a), string(b), p.event)
	}
}
