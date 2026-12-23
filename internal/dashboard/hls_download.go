package dashboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

var (
	errHLSSize = errors.New("ข้อมูล HLS เกินขนาดที่รองรับ สูงสุด 256 MiB ต่อชิ้น รวม 16 GiB และไม่เกิน 10,000 ส่วนตามขนาดที่ตั้งไว้")
	errSegment = errors.New("ข้อมูลชิ้นวิดีโอ HLS ไม่สมบูรณ์")
	errHLSDisk = errors.New("บันทึกวิดีโอชั่วคราวไม่ได้ ตรวจพื้นที่ว่างของ Worker")
)

func validRange(value string, s hlsSegment) bool {
	prefix := fmt.Sprintf("bytes %d-%d/", s.offset, s.offset+s.length-1)
	total, ok := strings.CutPrefix(value, prefix)
	if !ok {
		return false
	}
	if total == "*" {
		return true
	}
	n, err := strconv.ParseInt(total, 10, 64)
	return err == nil && n >= s.offset+s.length
}

func downloadSegment(ctx context.Context, c *http.Client, s hlsSegment, dst io.Writer, limit int64) error {
	req, err := mediaRequest(ctx, s.url)
	if err != nil {
		return err
	}
	if s.length > 0 {
		if s.length > limit {
			return errHLSSize
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s.offset, s.offset+s.length-1))
	}
	resp, err := c.Do(req)
	if err != nil {
		return errors.New("เชื่อมต่อแหล่งวิดีโอไม่ได้")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if s.length > 0 {
		if resp.StatusCode != 206 || !validRange(resp.Header.Get("Content-Range"), s) || resp.ContentLength >= 0 && resp.ContentLength != s.length {
			return errSegment
		}
		limit = s.length
	} else if resp.StatusCode != 200 || resp.Header.Get("Content-Range") != "" {
		return errSegment
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return errSegment
	}
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return errSegment
	}
	if resp.ContentLength > limit {
		return errHLSSize
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	var fileErr *os.PathError
	if errors.As(err, &fileErr) {
		return errHLSDisk
	}
	if err != nil || n == 0 || s.length > 0 && n != s.length || resp.ContentLength >= 0 && n != resp.ContentLength {
		return errSegment
	}
	if n > limit {
		return errHLSSize
	}
	return nil
}

func fetchSegment(ctx context.Context, c *http.Client, s hlsSegment, name string, limit int64) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		f, e := os.Create(name)
		if e != nil {
			return errHLSDisk
		}
		err = downloadSegment(ctx, c, s, f, limit)
		if f.Close() != nil {
			return errHLSDisk
		}
		if err == nil || errors.Is(err, errHLSSize) || errors.Is(err, errHLSDisk) || ctx.Err() != nil {
			break
		}
	}
	return err
}

func trackName(i int) string             { return fmt.Sprintf("track-%d.bin", i) }
func pieceName(track, number int) string { return fmt.Sprintf("piece-%d-%05d.ts", track, number) }
func listName(track int) string          { return fmt.Sprintf("list-%d.ffconcat", track) }

// Standalone TS/AAC segments must remain independent inputs. Fragmented
// MP4 media fragments instead share one initialization section (EXT-X-MAP).
func downloadTrack(ctx context.Context, c *http.Client, dir string, index int, p hlsPlaylist, progress *remoteProgress, limit int64) (result error) {
	var out *os.File
	if p.fmp4 {
		f, err := os.Create(filepath.Join(dir, trackName(index)))
		if err != nil {
			return errHLSDisk
		}
		out = f
		defer func() {
			if err := out.Close(); err != nil && result == nil {
				result = errHLSDisk
			}
		}()
	}
	const batch = 4
	for start := 0; start < len(p.segments); start += batch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		group, groupCtx := errgroup.WithContext(ctx)
		end := min(start+batch, len(p.segments))
		remaining := limit - progress.event.Done
		for i := start; i < end; i++ {
			group.Go(func() error {
				name := filepath.Join(dir, pieceName(index, i))
				if err := fetchSegment(groupCtx, c, p.segments[i], name, min(int64(256<<20), remaining)); err != nil {
					return fmt.Errorf("ดาวน์โหลดชิ้นที่ %d ไม่สำเร็จ (%w)", i+1, err)
				}
				return nil
			})
		}
		if err := group.Wait(); err != nil {
			return err
		}
		for i := start; i < end; i++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name := filepath.Join(dir, pieceName(index, i))
			info, err := os.Stat(name)
			if err != nil {
				return errHLSDisk
			}
			if info.Size() > limit-progress.event.Done {
				return errHLSSize
			}
			if out != nil {
				f, err := os.Open(name)
				if err != nil {
					return errHLSDisk
				}
				n, err := io.Copy(out, f)
				f.Close()
				if err != nil || n != info.Size() || os.Remove(name) != nil {
					return errHLSDisk
				}
			}
			progress.event.Done += info.Size()
			progress.event.Segments++
		}
		if progress.event.Segments == progress.event.SegmentCount || time.Since(progress.last) > 350*time.Millisecond {
			if progress.report() != nil {
				return context.Canceled
			}
		}
	}
	return nil
}
