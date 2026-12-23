package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestScraperLocalSettings(t *testing.T) {
	for raw, want := range map[string]string{
		"":                                              "",
		"http://localhost:8081/scraper/":                "http://localhost:8081/scraper",
		"localhost:8081":                                "http://localhost:8081/scraper",
		"127.0.0.1:8081/scraper":                        "http://127.0.0.1:8081/scraper",
		"http://[::1]:8081":                             "http://[::1]:8081/scraper",
		"https://192.168.1.20:8081/":                    "https://192.168.1.20:8081/scraper",
		"http://172.20.0.2:8081":                        "http://172.20.0.2:8081/scraper",
		"http://10.0.0.5:8081":                          "http://10.0.0.5:8081/scraper",
		"http://[fd00::3]:8081":                         "http://[fd00::3]:8081/scraper",
		"https://scrape.example/api/scraper":            "https://scrape.example/api/scraper",
		"\u200bhttp://93.184.216.34:8081/scraper\u200b": "http://93.184.216.34:8081/scraper",
	} {
		got, err := normalizedScraper(raw)
		if err != nil || got != want {
			t.Errorf("%q: got %q (%v), want %q", raw, got, err, want)
		}
	}
	for _, bad := range []string{
		"http://169.254.169.254/scraper",
		"http://0.0.0.0:8081",
		"http://[::]:8081",
		"http://[fe80::1]/scraper",
		"http://168.63.129.16/scraper",
		"http://[::ffff:169.254.169.254]",
		"https://127.0.0.1:0",
		"https://localhost:99999",
		"ftp://localhost",
		"http://secret@127.0.0.1:8081",
		"http://localhost:8081?secret=x",
		"http://localhost:8081#frag",
		"http://localhost:8081/other",
		"http://10.0.0.1/api/../scraper",
	} {
		if got, err := normalizedScraper(bad); err == nil {
			t.Errorf("accepted %q as %q", bad, got)
		}
	}
}

func TestScraperLocalPostIsIsolated(t *testing.T) {
	page, _ := url.Parse("https://missav.ai/en/example")
	for _, host := range []string{"127.0.0.1", "localhost"} {
		t.Run(host, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/scraper" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				fmt.Fprint(w, `{"success":true,"data":{"code":"abc-123","m3u8Url":"https://media.example/master.m3u8"}}`)
			}))
			defer s.Close()
			d := &Server{remote: newRemoteClient()}
			client := d.mediaClient()
			defer client.CloseIdleConnections()
			endpoint := strings.Replace(s.URL, "127.0.0.1", host, 1)
			media, name, err := scrapeMissAV(t.Context(), client, endpoint, page)
			if err != nil || media == nil || media.String() != "https://media.example/master.m3u8" || name != "ABC-123.mp4" {
				t.Fatal(media, name, err)
			}
			for _, c := range []*http.Client{client, d.remote} {
				if resp, err := c.Get(s.URL); err == nil {
					resp.Body.Close()
					t.Fatal("private access leaked into normal download client")
				}
			}
		})
	}
}

func TestScraperLocalRejectsRedirectAndPrivateMedia(t *testing.T) {
	page, _ := url.Parse("https://missav.ai/en/example")
	for _, redirect := range []bool{true, false} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/scraper" {
				t.Error("unexpected follow up request")
				return
			}
			if redirect {
				http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
				return
			}
			fmt.Fprint(w, `{"success":true,"data":{"m3u8Url":"http://127.0.0.1:1234/playlist.m3u8"}}`)
		}))
		_, _, err := scrapeMissAV(t.Context(), newRemoteClient(), s.URL, page)
		s.Close()
		if err == nil {
			t.Errorf("unexpected success for redirect=%t", redirect)
		}
	}
}
