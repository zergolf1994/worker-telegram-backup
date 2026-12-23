package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"worker-telegram-backup/internal/backup"
)

const missingFFmpeg = "ต้องติดตั้ง FFmpeg ใน PATH ของเครื่อง Worker ก่อนใช้ MissAV"

func ffprobeAvailable() bool {
	_, err := exec.LookPath("ffprobe")
	return err == nil
}

func ffmpegAvailable() bool {
	_, err := exec.LookPath("ffmpeg")
	return err == nil
}

// Only an explicit loopback name or local IP literal may use the scraper's
// private connection. An arbitrary DNS name still uses the public dialer.
func localScraperHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate()
}

func normalizedScraper(raw string) (string, error) {
	raw = strings.TrimFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || r == '\u200b' || r == '\ufeff' })
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, "?#") {
		return "", errors.New("URL Scraping ต้องไม่มีพารามิเตอร์ ? หรือส่วนท้าย #")
	}
	short := !strings.Contains(raw, "://")
	if short {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || validateHTTPURL(u) != nil {
		return "", errors.New("ตรวจสอบ URL Scraping ใช้ HTTP หรือ HTTPS พร้อมพอร์ตที่ถูกต้อง และไม่ใส่ชื่อผู้ใช้หรือรหัสผ่าน")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	if localScraperHost(u.Hostname()) {
		if u.Path != "" && u.Path != "/scraper" {
			return "", errors.New("URL Scraping ภายในใช้เส้นทาง /scraper เช่น http://127.0.0.1:8081/scraper")
		}
	} else if short || validateRemoteURL(u) != nil {
		return "", errors.New("URL Scraping ต้องเป็นลิงก์ HTTP/HTTPS สาธารณะ หรือระบุ localhost หรือ IP ภายในโดยตรง")
	}
	if !strings.HasSuffix(u.Path, "/scraper") {
		u.Path += "/scraper"
	}
	if len(u.String()) > 2048 {
		return "", errors.New("URL Scraping ยาวเกิน 2,048 ไบต์")
	}
	return u.String(), nil
}

// Use an independent connection pool only for POST /scraper. Verify the
// actual socket address and never use this transport for the returned media.
func localScraperTransport(host string) *http.Transport {
	pinned, _ := netip.ParseAddr(host)
	dialer := net.Dialer{Timeout: 15 * time.Second, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		dst, err := netip.ParseAddrPort(address)
		if err != nil {
			return errBlockedAddress
		}
		ip := dst.Addr().Unmap()
		if strings.EqualFold(host, "localhost") && ip.IsLoopback() {
			return nil
		}
		if pinned.IsValid() && pinned.Unmap() == ip && (ip.IsLoopback() || ip.IsPrivate()) {
			return nil
		}
		return errBlockedAddress
	}}
	return &http.Transport{
		DialContext: dialer.DialContext, DisableKeepAlives: true,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 120 * time.Second, MaxResponseHeaderBytes: 64 << 10,
	}
}

func isMissAV(u *url.URL) bool {
	host := strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
	return host == "missav.ai" || host == "missav.ws"
}

func missavFilename(code, title, slug string) string {
	for _, s := range []string{strings.ToUpper(strings.TrimSpace(code)), title, slug, "MissAV"} {
		if strings.Contains(s, "://") {
			continue
		}
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || strings.ContainsRune(`<>:"/\|?*`, r) {
				return '_'
			}
			return r
		}, s)
		s = strings.Trim(s, " .")
		if len(s) > 236 {
			s = s[:236]
			for !utf8.ValidString(s) {
				s = s[:len(s)-1]
			}
		}
		if s != "" {
			if strings.HasSuffix(strings.ToLower(s), ".mp4") {
				return s
			}
			return s + ".mp4"
		}
	}
	return "MissAV.mp4"
}

// Give each job its own bounded connection pool. Keep the public-address
// dialer and redirect checks used by ordinary remote uploads.
func (d *Server) mediaClient() *http.Client {
	client := *d.remote
	if tr, ok := client.Transport.(*http.Transport); ok {
		t := tr.Clone()
		t.DisableKeepAlives = false
		t.IdleConnTimeout = 30 * time.Second
		t.MaxIdleConns = 8
		t.MaxIdleConnsPerHost = 4
		t.ResponseHeaderTimeout = 120 * time.Second
		client.Transport = t
	}
	client.Timeout = 120 * time.Second
	return &client
}

// Retry temporary upstream failures only. The only POST here is a read-only
// scraper query, with a replayable JSON body.
func requestMetadata(client *http.Client, req *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		r := req.Clone(req.Context())
		if attempt > 0 && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			r.Body = body
		}
		resp, err := client.Do(r)
		if attempt == 2 || req.Context().Err() != nil || errors.Is(err, errBlockedAddress) ||
			err == nil && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}
		if resp != nil {
			resp.Body.Close()
		}
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
}

func readMetadata(resp *http.Response, maxBytes int64) ([]byte, error) {
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, errors.New("ข้อมูลใหญ่เกินกำหนด")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || int64(len(b)) > maxBytes {
		return nil, errors.New("อ่านข้อมูลไม่ได้")
	}
	return b, nil
}

func scrapeMissAV(ctx context.Context, client *http.Client, endpoint string, page *url.URL) (*url.URL, string, error) {
	endpoint, err := normalizedScraper(endpoint)
	if err != nil || endpoint == "" {
		return nil, "", errors.New("ตรวจสอบ URL Scraping ในการตั้งค่า Worker")
	}
	if strings.Trim(page.Path, "/") == "" {
		return nil, "", errors.New("กรุณาใช้ลิงก์หน้าวิดีโอ MissAV")
	}
	// Match the canonical URL expected by the scraper. Never forward query
	// parameters, cookies or credentials supplied to the dashboard.
	body, _ := json.Marshal(map[string]string{"url": "https://missav.ai" + page.EscapedPath()})
	scraper := *client
	scraper.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, "", errors.New("URL Scraping ไม่ถูกต้อง")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if host := req.URL.Hostname(); localScraperHost(host) {
		scraper.Transport = localScraperTransport(host)
	}
	resp, err := requestMetadata(&scraper, req)
	if err != nil {
		return nil, "", errors.New("เชื่อมต่อ scraper ไม่สำเร็จ ตรวจสอบ URL Scraping และการเชื่อมต่อของ Worker")
	}
	b, err := readMetadata(resp, 1<<20)
	if err != nil {
		return nil, "", fmt.Errorf("scraper ตอบกลับไม่สำเร็จ (%w)", err)
	}
	var result struct {
		Success bool
		Data    struct {
			M3U8URL     string `json:"m3u8Url"`
			Code, Title string
			Accessible  *bool
		}
	}
	if json.Unmarshal(b, &result) != nil || !result.Success || result.Data.Accessible != nil && !*result.Data.Accessible {
		return nil, "", errors.New("scraper อ่านวิดีโอ MissAV ไม่ได้ ตรวจสอบลิงก์หรือสิทธิ์เข้าถึง")
	}
	u, err := url.Parse(strings.TrimSpace(result.Data.M3U8URL))
	if err != nil || validateRemoteURL(u) != nil {
		return nil, "", errors.New("scraper ไม่ได้ส่งลิงก์ HLS สาธารณะที่ใช้งานได้")
	}
	return u, missavFilename(result.Data.Code, result.Data.Title, path.Base(page.Path)), nil
}

func (d *Server) transferMissAV(req *http.Request, channel string, partSize int64, target backup.UploadTarget, p *remoteProgress) (backup.File, int, string) {
	ctx := req.Context()
	fail := func(code int, reason string) (backup.File, int, string) {
		if ctx.Err() != nil {
			reason = "การโอนถูกยกเลิก"
		}
		return backup.File{}, code, reason
	}
	p.event = remoteEvent{Stage: "scraping", Name: "MissAV"}
	if p.report() != nil {
		return fail(502, "การโอนถูกยกเลิก")
	}
	client := d.mediaClient()
	defer client.CloseIdleConnections()
	master, name, err := scrapeMissAV(ctx, client, d.scraperURL, req.URL)
	if err != nil {
		return fail(502, err.Error())
	}
	tracks, err := loadHLSTracks(ctx, client, master)
	if err != nil {
		return fail(502, err.Error())
	}
	dir, err := os.MkdirTemp(d.staging, "missav-*")
	if err != nil {
		return fail(507, "สร้างโฟลเดอร์ชั่วคราวไม่ได้ ตรวจพื้นที่ว่างของ Worker")
	}
	defer os.RemoveAll(dir)
	p.event = remoteEvent{Stage: "hls", Name: name}
	for _, track := range tracks {
		p.event.SegmentCount += len(track.segments)
	}
	if p.report() != nil {
		return fail(502, "การโอนถูกยกเลิก")
	}
	limit := min(int64(16<<30), partSize*backup.MaxParts)
	for i, track := range tracks {
		if err := downloadTrack(ctx, client, dir, i, track, p, limit); err != nil {
			if errors.Is(err, errHLSSize) {
				return fail(413, err.Error())
			}
			if errors.Is(err, errHLSDisk) {
				return fail(507, err.Error())
			}
			return fail(502, err.Error())
		}
	}
	p.event = remoteEvent{Name: name}
	if err := remuxHLS(ctx, dir, tracks, p); err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return fail(502, "การโอนถูกยกเลิก")
		}
		log.Printf("MissAV MP4 failed · %v", err)
		code := 422
		if errors.Is(err, errHLSDisk) {
			code = 507
		} else if errors.Is(err, errMediaTool) {
			code = 503
		}
		return fail(code, "รวม MP4 ไม่สำเร็จ · "+err.Error())
	}
	// Free HLS inputs before the Telegram uploader stages its own parts.
	for i, track := range tracks {
		if track.fmp4 {
			os.Remove(filepath.Join(dir, trackName(i)))
			continue
		}
		for j := range track.segments {
			os.Remove(filepath.Join(dir, pieceName(i, j)))
		}
		os.Remove(filepath.Join(dir, listName(i)))
	}
	src, err := os.Open(filepath.Join(dir, "video.mp4"))
	if err != nil {
		return fail(500, "เปิดไฟล์ MP4 ชั่วคราวไม่ได้")
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil || st.Size() == 0 {
		return fail(422, "ไฟล์ MP4 ที่ได้ไม่สมบูรณ์")
	}
	if st.Size() > partSize*backup.MaxParts {
		return fail(413, "ไฟล์มีมากกว่า 10,000 ส่วน กรุณาเพิ่มขนาดต่อส่วน")
	}
	return d.uploadRemoteSource(req, channel, partSize, target, p, name, st.Size(), src)
}
