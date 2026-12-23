package dashboard

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

var errHLSPlaylist = errors.New("เพลย์ลิสต์ HLS ไม่สมบูรณ์หรือไม่รองรับ")

type hlsSegment struct {
	url            *url.URL
	offset, length int64
	seconds        float64
}

type hlsPlaylist struct {
	video, audio *url.URL
	segments     []hlsSegment
	fmp4         bool
	duration     float64
}

// A quoted attribute may include commas, for example CODECS or a signed URI.
func hlsAttrs(line string) map[string]string {
	_, s, _ := strings.Cut(line, ":")
	attrs := map[string]string{}
	for s != "" {
		key, rest, ok := strings.Cut(s, "=")
		if !ok {
			break
		}
		var val string
		if strings.HasPrefix(rest, "\"") {
			val, rest, ok = strings.Cut(rest[1:], "\"")
			if !ok {
				break
			}
			s = strings.TrimPrefix(rest, ",")
		} else {
			val, s, _ = strings.Cut(rest, ",")
		}
		attrs[strings.TrimSpace(key)] = val
	}
	return attrs
}

func hlsRef(base *url.URL, ref string) (*url.URL, error) {
	if ref == "" || len(ref) > 16384 {
		return nil, errHLSPlaylist
	}
	u, err := base.Parse(ref)
	if err != nil || validateRemoteURL(u) != nil {
		return nil, errors.New("ปลายทางในเพลย์ลิสต์ HLS ไม่ได้รับอนุญาต")
	}
	return u, nil
}

func (p *hlsPlaylist) appendSegment(base *url.URL, ref, span string) error {
	if len(p.segments) >= 50000 {
		return errors.New("วิดีโอ HLS มีจำนวนชิ้นเกินกำหนด")
	}
	u, err := hlsRef(base, ref)
	if err != nil {
		return err
	}
	seg := hlsSegment{url: u}
	if span != "" {
		length, offset, explicit := strings.Cut(span, "@")
		seg.length, err = strconv.ParseInt(length, 10, 64)
		if err != nil || seg.length <= 0 {
			return errHLSPlaylist
		}
		if explicit {
			seg.offset, err = strconv.ParseInt(offset, 10, 64)
		} else {
			if len(p.segments) == 0 {
				return errHLSPlaylist
			}
			prev := p.segments[len(p.segments)-1]
			if prev.length == 0 || prev.url.String() != u.String() {
				return errHLSPlaylist
			}
			seg.offset = prev.offset + prev.length
		}
		if err != nil || seg.offset < 0 || seg.offset > math.MaxInt64-seg.length {
			return errHLSPlaylist
		}
	}
	p.segments = append(p.segments, seg)
	return nil
}

func parseHLS(base *url.URL, body []byte) (hlsPlaylist, error) {
	var p hlsPlaylist
	var variant map[string]string
	var bestPixels, bestBandwidth int64
	var audioGroup, span string
	var media, end bool
	var seconds float64
	audios := map[string]string{}
	lines := strings.Split(strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff")), "\n")
	if len(lines) > 250000 || strings.TrimSpace(lines[0]) != "#EXTM3U" {
		return p, errHLSPlaylist
	}
	for _, raw := range lines[1:] {
		s := strings.TrimSpace(raw)
		tag, rest, _ := strings.Cut(s, ":")
		switch tag {
		case "#EXT-X-KEY", "#EXT-X-SESSION-KEY":
			if hlsAttrs(s)["METHOD"] != "NONE" {
				return p, errors.New("ไม่รองรับวิดีโอ HLS ที่เข้ารหัส")
			}
		case "#EXT-X-MEDIA":
			attrs := hlsAttrs(s)
			group := attrs["GROUP-ID"]
			if attrs["TYPE"] == "AUDIO" && group != "" {
				if _, found := audios[group]; !found || attrs["DEFAULT"] == "YES" {
					audios[group] = attrs["URI"]
				}
			}
		case "#EXT-X-STREAM-INF":
			if variant != nil || media {
				return p, errHLSPlaylist
			}
			variant = hlsAttrs(s)
		case "#EXT-X-MAP":
			if len(p.segments) != 0 {
				return p, errHLSPlaylist
			}
			attrs := hlsAttrs(s)
			if err := p.appendSegment(base, attrs["URI"], attrs["BYTERANGE"]); err != nil {
				return p, err
			}
			p.fmp4 = true
		case "#EXT-X-BYTERANGE":
			if span != "" || rest == "" {
				return p, errHLSPlaylist
			}
			span = rest
		case "#EXTINF":
			if media || end {
				return p, errHLSPlaylist
			}
			value, _, _ := strings.Cut(rest, ",")
			duration, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 || duration > 86400 {
				return p, errHLSPlaylist
			}
			seconds = duration
			media = true
		case "#EXT-X-GAP", "#EXT-X-I-FRAMES-ONLY", "#EXT-X-PART":
			return p, errHLSPlaylist
		case "#EXT-X-ENDLIST":
			end = true
		default:
			if s == "" || s[0] == '#' {
				continue
			}
			if variant != nil {
				w, h, _ := strings.Cut(variant["RESOLUTION"], "x")
				width, _ := strconv.ParseUint(w, 10, 24)
				height, _ := strconv.ParseUint(h, 10, 24)
				pixels := int64(width * height)
				bw, _ := strconv.ParseInt(variant["BANDWIDTH"], 10, 64)
				if p.video == nil || pixels > bestPixels || pixels == bestPixels && bw > bestBandwidth {
					u, err := hlsRef(base, s)
					if err != nil {
						return p, err
					}
					p.video, bestPixels, bestBandwidth, audioGroup = u, pixels, bw, variant["AUDIO"]
				}
				variant = nil
			} else {
				if !media || end {
					return p, errHLSPlaylist
				}
				if err := p.appendSegment(base, s, span); err != nil {
					return p, err
				}
				p.segments[len(p.segments)-1].seconds = seconds
				p.duration += seconds
				span, media = "", false
			}
		}
	}
	if variant != nil || media || span != "" {
		return p, errHLSPlaylist
	}
	if p.video != nil {
		if len(p.segments) > 0 {
			return p, errHLSPlaylist
		}
		if audioGroup != "" {
			ref, ok := audios[audioGroup]
			if !ok {
				return p, errHLSPlaylist
			}
			if ref != "" {
				a, err := hlsRef(base, ref)
				if err != nil {
					return p, err
				}
				p.audio = a
			}
		}
	} else if !end || len(p.segments) == 0 || p.fmp4 && len(p.segments) < 2 {
		return p, errors.New("รองรับเฉพาะเพลย์ลิสต์วิดีโอ HLS ที่จบแล้วและมีข้อมูลครบ")
	}
	return p, nil
}

func mediaRequest(ctx context.Context, u *url.URL) (*http.Request, error) {
	if validateRemoteURL(u) != nil {
		return nil, errBlockedAddress
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errBlockedAddress
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Safari/537.36")
	host := strings.ToLower(u.Hostname())
	if host == "surrit.com" || strings.HasSuffix(host, ".surrit.com") {
		req.Header.Set("Origin", "https://missav.ai")
		req.Header.Set("Referer", "https://missav.ai/")
	}
	return req, nil
}

func readHLS(ctx context.Context, c *http.Client, u *url.URL) (hlsPlaylist, error) {
	req, err := mediaRequest(ctx, u)
	if err != nil {
		return hlsPlaylist{}, err
	}
	resp, err := requestMetadata(c, req)
	if err != nil {
		return hlsPlaylist{}, errors.New("เชื่อมต่อแหล่งวิดีโอ HLS ไม่ได้")
	}
	data, err := readMetadata(resp, 4<<20)
	if err != nil {
		return hlsPlaylist{}, fmt.Errorf("อ่านเพลย์ลิสต์ HLS ไม่สำเร็จ (%w)", err)
	}
	return parseHLS(resp.Request.URL, data)
}

// Resolve a master playlist to the highest resolution and its default audio.
// A direct media playlist works without a master.
func loadHLSTracks(ctx context.Context, c *http.Client, master *url.URL) ([]hlsPlaylist, error) {
	var audio *url.URL
	for depth := 0; depth < 4; depth++ {
		p, err := readHLS(ctx, c, master)
		if err != nil {
			return nil, err
		}
		if p.video != nil {
			if p.audio != nil {
				audio = p.audio
			}
			master = p.video
			continue
		}
		if audio == nil {
			return []hlsPlaylist{p}, nil
		}
		a, err := readHLS(ctx, c, audio)
		if err != nil {
			return nil, err
		}
		if a.video != nil {
			return nil, errHLSPlaylist
		}
		return []hlsPlaylist{p, a}, nil
	}
	return nil, errHLSPlaylist
}
